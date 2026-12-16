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
)

var (
	configureFile      string
	configureInbound   []string
	configureOutbound  []string
	configureSubnet    string
	configureMTU       int
	configureOverwrite bool
)

var configureCmd = &cobra.Command{
	Use:   "configure NAME [flags]",
	Short: "Create a network namespace, or add routes to a running one",
	Long: `Create the namespace NAME if it isn't running, or add routes to it if it is, and
print it as JSON. Commands running in it keep running. NAME can be any string that isn't empty and
has no control characters; put -- before one that starts with -.

Routes:
  --inbound [[EXTERNAL_IP:]EXTERNAL_PORT:]INTERNAL_PORT
      Listen on EXTERNAL_PORT on the host, on EXTERNAL_IP or every address, and carry each
      connection to INTERNAL_PORT inside. A lone port is the same port on both sides.
      EXTERNAL_PORT 0 takes a free port, which status.routes shows. An IPv6 EXTERNAL_IP goes in
      brackets: [::1]:8080:3000.
  --outbound internet[:EXTERNAL_PORT]
      Reach public addresses, on every port or only EXTERNAL_PORT, and the host's DNS resolvers.
      The host's own addresses aren't public.
  --outbound host[:[EXTERNAL_PORT:]INTERNAL_PORT]
      Reach the host's localhost, on every port or only one. TCP to 127.0.0.1:INTERNAL_PORT
      inside reaches the host's EXTERNAL_PORT (the same port by default), unless a command
      inside listens on it. TCP and UDP to status.gateway reach the host too, as do other
      namespaces' inbound ports and Docker's published ports.
  --outbound docker:EXTERNAL_IP
      Use the host's Docker daemon, at DOCKER_HOST inside. Containers publish their ports on
      EXTERNAL_IP on the host, and those ports reach localhost inside.
Private, link-local and special-purpose addresses, such as the cloud's metadata server, are
never reachable.
A route given twice counts once. Routes given that listen on the same host port, or two routes to
Docker, are an error.

On a running namespace:
  - A route it already has stays as it is, so configuring it twice the same way changes nothing.
  - An inbound route on a host port it already listens on replaces that route, and a route to
    Docker replaces the one it has. Other routes are added.
  - --overwrite replaces all its routes with the ones given, which is how routes are removed.
  - --subnet and --mtu can't change: delete the namespace first.
Inbound routes that stay keep their host ports and connections. Outbound changes apply to new
connections.

-f takes a namespace as JSON, as get prints it, ignoring status. Its routes count as given.

--subnet is a private IPv4 subnet, from /8 to /29, inside 10.0.0.0/8, 172.16.0.0/12,
192.168.0.0/16 or 100.64.0.0/10. --mtu is from 68 to 65520.

Concurrent configures of one name are safe: one creates the namespace, and the others add their
routes to it.`,
	Example: `  network-namespace configure web --inbound 32001:3000 --outbound internet
  network-namespace configure web --outbound host:15432:5432
  network-namespace configure web --overwrite --inbound 32001:3000
  network-namespace get web | jq 'del(.spec.routes[] | select(.to_internet))' |
    network-namespace configure web --overwrite -f -`,
	Args: cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		name := args[0]
		if err := api.ValidateName(name); err != nil {
			return err
		}

		var spec api.Spec

		if configureFile != "" {
			namespace, err := readNamespace(configureFile)
			if err != nil {
				return err
			}

			if namespace.Name != "" && namespace.Name != name {
				return fmt.Errorf("%s describes %s, not %s", configureFile, namespace.Name, name)
			}

			spec = namespace.Spec
		}

		for _, s := range configureInbound {
			route, err := api.ParseInboundRoute(s)
			if err != nil {
				return err
			}

			spec.Routes = append(spec.Routes, route)
		}

		for _, s := range configureOutbound {
			route, err := api.ParseOutboundRoute(s)
			if err != nil {
				return err
			}

			spec.Routes = append(spec.Routes, route)
		}

		spec = spec.WithoutDuplicates()
		spec.Subnet = cmp.Or(configureSubnet, spec.Subnet)
		spec.MTU = cmp.Or(configureMTU, spec.MTU)

		if err := spec.WithDefaults().Validate(); err != nil {
			return err
		}

		namespace, err := updateOrStart(name, spec)
		if err != nil {
			return err
		}

		return printJSON(cmd.OutOrStdout(), namespace)
	},
}

// updateOrStart changes the running namespace `name` to `spec`, adding its routes or, with
// --overwrite, replacing them, or starts the namespace if it isn't running. It holds the
// namespace's lock while it checks again and starts it, so when another configure is starting it,
// this one waits, then adds to it.
func updateOrStart(name string, spec api.Spec) (api.Namespace, error) {
	namespace, err := update(name, spec)
	if !errors.Is(err, client.ErrNotRunning) {
		return namespace, err
	}

	unlock, err := client.Lock(namespacesDir, name)
	if err != nil {
		return api.Namespace{}, err
	}
	defer unlock()

	namespace, err = update(name, spec)
	if !errors.Is(err, client.ErrNotRunning) {
		return namespace, err
	}

	return start(name, spec)
}

// update adds `spec`'s routes to the running namespace `name`, or, with --overwrite, replaces its
// routes with them.
func update(name string, spec api.Spec) (api.Namespace, error) {
	c := client.New(namespacesDir, name)
	if configureOverwrite {
		return c.Update(spec)
	}

	return c.Add(spec)
}

// start starts the namespace `name` as `spec` describes, in a daemon in the background, and waits
// until it's serving. The caller holds the namespace's lock.
func start(name string, spec api.Spec) (api.Namespace, error) {
	logPath := api.LogPath(namespacesDir, name)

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
	rootCmd.AddCommand(configureCmd)

	flags := configureCmd.Flags()
	flags.StringVarP(&configureFile, "filename", "f", "", "a namespace as JSON, or - for stdin")
	flags.StringArrayVar(&configureInbound, "inbound", nil, "a route in; repeat for more")
	flags.StringArrayVar(&configureOutbound, "outbound", nil, "a route out; repeat for more")
	flags.StringVar(&configureSubnet, "subnet", "",
		"the private IPv4 subnet between the namespace and its gateway (default "+
			api.DefaultSubnet+")")
	flags.IntVar(&configureMTU, "mtu", 0,
		"the MTU between the namespace and its gateway, from "+strconv.Itoa(api.MinMTU)+" to "+
			strconv.Itoa(api.MaxMTU)+" (default "+strconv.Itoa(api.DefaultMTU)+")")
	flags.BoolVar(&configureOverwrite, "overwrite", false,
		"replace a running namespace's routes with the ones given, instead of adding them")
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
