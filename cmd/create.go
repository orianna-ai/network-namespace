package cmd

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"github.com/orianna-ai/network-namespace/internal/api"
	"github.com/orianna-ai/network-namespace/internal/client"
	"github.com/orianna-ai/network-namespace/internal/paths"
)

var (
	createFile   string
	createSubnet string
	createMTU    int
)

var createCmd = &cobra.Command{
	Use:   "create NAME [-f FILE] [--subnet SUBNET] [--mtu MTU]",
	Short: "Create a network namespace",
	Long: `Create the namespace NAME and print it as JSON. A new namespace has no routes: add
them with route, or give them here with -f. If NAME is already running, create isn't an error: it
leaves the namespace running and adds -f's routes to it.

-f FILE is a namespace as JSON, in the form get prints, or - for stdin. Its routes, subnet and mtu
are used, and its name, if given, must be NAME. status is ignored.

--subnet is a private IPv4 subnet, from /8 to /29, inside 10.0.0.0/8, 172.16.0.0/12,
192.168.0.0/16 or 100.64.0.0/10. --mtu is from 68 to 65520. Neither can change on a running
namespace: delete it first.

Concurrent creates of one name are safe: one creates the namespace, and the others add their
routes to it.`,
	DisableFlagsInUseLine: true,
	Example: `  network-namespace create web
  network-namespace create web -f web.json
  network-namespace create web --subnet 10.8.0.0/24`,
	Args: cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		name := args[0]
		if err := api.ValidateName(name); err != nil {
			return err
		}

		var spec api.NamespaceSpec

		if createFile != "" {
			var err error
			if spec, err = readSpec(createFile, name); err != nil {
				return err
			}
		}

		spec.Subnet = cmp.Or(createSubnet, spec.Subnet)
		spec.MTU = cmp.Or(createMTU, spec.MTU)

		if err := spec.WithDefaults().Validate(); err != nil {
			return err
		}

		namespace, err := addOrStart(name, spec)
		if err != nil {
			return err
		}

		return printJSON(cmd.OutOrStdout(), namespace)
	},
}

// addOrStart adds `spec`'s routes to the running namespace `name`, or starts the namespace if it
// isn't running. It holds the namespace's lock while it checks again and starts it, so when another
// create is starting it, this one waits, then adds to it.
func addOrStart(name string, spec api.NamespaceSpec) (api.Namespace, error) {
	c := client.New(namespacesDir, name)

	namespace, err := c.Add(spec)
	if !errors.Is(err, client.ErrNotRunning) {
		return namespace, err
	}

	unlock, err := client.Lock(namespacesDir, name)
	if err != nil {
		return api.Namespace{}, err
	}
	defer unlock()

	namespace, err = c.Add(spec)
	if !errors.Is(err, client.ErrNotRunning) {
		return namespace, err
	}

	return start(name, spec)
}

// start starts the namespace `name` as `spec` describes, in a daemon in the background, and waits
// until it's serving. The caller holds the namespace's lock.
func start(name string, spec api.NamespaceSpec) (api.Namespace, error) {
	logPath := paths.Log(paths.Dir(namespacesDir, name))

	logFile, err := os.OpenFile(logPath, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		return api.Namespace{}, err
	}
	defer logFile.Close()

	if _, err := fmt.Fprintf(
		logFile,
		"--- %s: starting %s ---\n",
		time.Now().Format(time.RFC3339),
		name,
	); err != nil {
		return api.Namespace{}, err
	}

	logStart, err := logFile.Seek(0, io.SeekEnd)
	if err != nil {
		return api.Namespace{}, err
	}

	specJSON, err := json.Marshal(spec)
	if err != nil {
		return api.Namespace{}, err
	}

	self, err := os.Executable()
	if err != nil {
		return api.Namespace{}, err
	}

	statusReader, statusWriter, err := os.Pipe()
	if err != nil {
		return api.Namespace{}, err
	}
	defer statusReader.Close()

	process := exec.Command(self, daemonCommand, "--", name)
	process.Stdin = bytes.NewReader(specJSON)
	process.Stdout, process.Stderr = logFile, logFile
	process.ExtraFiles = []*os.File{statusWriter}
	process.SysProcAttr = &syscall.SysProcAttr{Setsid: true}

	err = process.Start()

	statusWriter.Close()

	if err != nil {
		return api.Namespace{}, err
	}

	status := readStatus(statusReader)

	exited := make(chan struct{})

	go func() {
		_ = process.Wait()

		close(exited)
	}()

	c := client.New(namespacesDir, name)
	deadline := time.After(30 * time.Second)

	for {
		select {
		case <-exited:
			if why := <-status; why != "" {
				return api.Namespace{}, fmt.Errorf("%s failed to start: %s", name, why)
			}

			return api.Namespace{}, fmt.Errorf(
				"%s failed to start: %s",
				name,
				strings.TrimSpace(readFrom(logPath, logStart)),
			)
		case <-deadline:
			_ = process.Process.Kill()

			return api.Namespace{}, fmt.Errorf("%s didn't start within 30s; see %s", name, logPath)
		case <-time.After(20 * time.Millisecond):
		}

		namespace, err := c.Get()
		if !errors.Is(err, client.ErrNotRunning) {
			return namespace, err
		}
	}
}

// readStatus reads the status pipe until the daemon closes it: why it failed to start, or nothing
// if it started.
func readStatus(r io.Reader) <-chan string {
	status := make(chan string, 1)

	go func() {
		data, _ := io.ReadAll(r)
		status <- strings.TrimSpace(string(data))
	}()

	return status
}

// readFrom reads the file at `path` from `offset` on.
func readFrom(path string, offset int64) string {
	file, err := os.Open(path)
	if err != nil {
		return err.Error()
	}
	defer file.Close()

	data, err := io.ReadAll(io.NewSectionReader(file, offset, 1<<20))
	if err != nil {
		return err.Error()
	}

	return string(data)
}

func init() {
	rootCmd.AddCommand(createCmd)

	flags := createCmd.Flags()
	flags.StringVarP(&createFile, "filename", "f", "",
		"a namespace as JSON in `FILE`, or - for stdin")
	flags.StringVar(&createSubnet, "subnet", "",
		"the private IPv4 `SUBNET` between the namespace and its gateway (default "+
			api.DefaultSubnet+")")
	flags.IntVar(&createMTU, "mtu", 0,
		"the `MTU` between the namespace and its gateway, from "+strconv.Itoa(api.MinMTU)+" to "+
			strconv.Itoa(api.MaxMTU)+" (default "+strconv.Itoa(api.DefaultMTU)+")")
}

// readSpec reads the spec of the namespace `name` from the namespace as JSON at `path`, or stdin if
// it's -, without duplicate routes. The JSON can leave out the name, but can't name another.
func readSpec(path, name string) (api.NamespaceSpec, error) {
	namespace, err := readNamespace(path)
	if err != nil {
		return api.NamespaceSpec{}, err
	}

	if namespace.Name != "" && namespace.Name != name {
		return api.NamespaceSpec{}, fmt.Errorf(
			"%s describes %s, not %s",
			path,
			namespace.Name,
			name,
		)
	}

	return namespace.WithoutDuplicates(), nil
}

// readNamespace reads a namespace as JSON from `path`, or stdin if it's -.
func readNamespace(path string) (api.Namespace, error) {
	file, source := os.Stdin, "stdin"

	if path != "-" {
		var err error
		if file, err = os.Open(path); err != nil {
			return api.Namespace{}, err
		}
		defer file.Close()

		source = path
	}

	var namespace api.Namespace

	err := api.Decode(file, &namespace)
	if errors.Is(err, api.ErrEmpty) {
		return api.Namespace{}, fmt.Errorf("%s is empty", source)
	}

	if err != nil {
		return api.Namespace{}, fmt.Errorf("%s: %w", source, err)
	}

	return namespace, nil
}
