package cmd

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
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
	Use:   "configure NAME [-f FILE] [--inbound ROUTE]... [--outbound ROUTE]... [--overwrite]",
	Short: "Create a network namespace, or add to its routes",
	Long: `Create a network namespace, or add routes to one that's running, and print it as JSON. A namespace runs in the background until it's deleted, and commands run in it with exec.

Configuring a running namespace adds the routes given to the ones it has. A route it already has is left as it is, and a route replaces the one it would clash with: an inbound route on the same host port, or the route to Docker. With --overwrite, the routes given replace all of its routes instead. Inbound routes that stay keep listening, with their connections, and keep the host port they picked. Outbound routes apply to new connections. A running namespace's subnet and MTU can't change.

Routes decide what reaches what, and nothing does without one.

An inbound route listens on a host port and carries connections to a port inside, as [[external_ip:]external_port:]internal_port. Host port 0 picks a free one.

An outbound route lets commands inside reach:
  internet            public addresses, and the host's DNS resolvers
  host                the host's localhost: 127.0.0.1 inside reaches the host on any port nothing inside listens on, and the gateway address always does
  docker:EXTERNAL_IP  the host's Docker daemon, at DOCKER_HOST inside; containers publish their ports on EXTERNAL_IP, and those ports reach localhost inside
internet and host can name one port: host:15432:5432 carries port 5432 inside to the host's 15432. Private and link-local addresses, like the pod network and the cloud's metadata server, are never reachable.`,
	Example: `  network-namespace configure web --inbound 32001:3000 --outbound internet
  network-namespace configure web --outbound host:15432:5432
  network-namespace configure web --overwrite --inbound 32001:3000
  network-namespace get web | jq 'del(.spec.routes[] | select(.to_internet))' | network-namespace configure web --overwrite -f -`,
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

			spec.AddRoute(route)
		}

		for _, s := range configureOutbound {
			route, err := api.ParseOutboundRoute(s)
			if err != nil {
				return err
			}

			spec.AddRoute(route)
		}

		spec.Subnet = cmp.Or(configureSubnet, spec.Subnet)
		spec.MTU = cmp.Or(configureMTU, spec.MTU)

		if err := spec.WithDefaults().Validate(); err != nil {
			return err
		}

		c := client.New(namespacesDir, name)

		namespace, err := c.Get()
		if err == nil {
			if !configureOverwrite {
				routes := spec.Routes
				spec.Routes = namespace.Spec.Routes
				for _, route := range routes {
					spec.AddRoute(route)
				}
			}

			updated, err := c.Update(spec)
			if err != nil {
				return err
			}

			return printJSON(cmd.OutOrStdout(), updated)
		}

		if !errors.Is(err, client.ErrNotRunning) {
			return err
		}

		if err := os.MkdirAll(namespacesDir, 0o700); err != nil {
			return err
		}

		logFile, err := os.Create(api.LogPath(namespacesDir, name))
		if err != nil {
			return err
		}
		defer logFile.Close()

		specJSON, err := json.Marshal(spec)
		if err != nil {
			return err
		}

		self, err := os.Executable()
		if err != nil {
			return err
		}

		serve := exec.Command(self, daemonCommand, name, string(specJSON))
		serve.Stdout, serve.Stderr = logFile, logFile
		serve.SysProcAttr = &syscall.SysProcAttr{Setsid: true}

		if err := serve.Start(); err != nil {
			return err
		}

		exited := make(chan struct{})
		go func() {
			_ = serve.Wait()
			close(exited)
		}()

		deadline := time.After(30 * time.Second)

		for {
			select {
			case <-exited:
				out, _ := os.ReadFile(api.LogPath(namespacesDir, name))
				return fmt.Errorf("%s failed to start: %s", name, strings.TrimSpace(string(out)))
			case <-deadline:
				_ = serve.Process.Kill()
				return fmt.Errorf("%s didn't start within 30s; see %s", name, api.LogPath(namespacesDir, name))
			case <-time.After(20 * time.Millisecond):
			}

			namespace, err := c.Get()
			if errors.Is(err, client.ErrNotRunning) {
				continue
			}

			if err != nil {
				return err
			}

			return printJSON(cmd.OutOrStdout(), namespace)
		}
	},
}

func init() {
	rootCmd.AddCommand(configureCmd)

	flags := configureCmd.Flags()
	flags.StringVarP(&configureFile, "filename", "f", "", "a namespace as JSON, as get prints it, or - for stdin")
	flags.StringArrayVar(&configureInbound, "inbound", nil, "route a host port to a port inside, as [[external_ip:]external_port:]internal_port, repeated for each one")
	flags.StringSliceVar(&configureOutbound, "outbound", nil, "route out to internet[:external_port], host[:[external_port:]internal_port] or docker:EXTERNAL_IP, repeated for each one")
	flags.StringVar(&configureSubnet, "subnet", "", "the subnet between the namespace and its gateway (default "+api.DefaultSubnet+")")
	flags.IntVar(&configureMTU, "mtu", 0, "the namespace's MTU (default "+strconv.Itoa(api.DefaultMTU)+")")
	flags.BoolVar(&configureOverwrite, "overwrite", false, "replace a running namespace's routes with the ones given, rather than adding them")
}

// readNamespace reads a namespace as JSON from `path`, or stdin if it's -.
func readNamespace(path string) (api.Namespace, error) {
	file := os.Stdin

	if path != "-" {
		var err error
		if file, err = os.Open(path); err != nil {
			return api.Namespace{}, err
		}
		defer file.Close()
	}

	namespace, err := api.DecodeNamespace(file)
	if err != nil {
		return api.Namespace{}, fmt.Errorf("%s: %w", path, err)
	}

	return namespace, nil
}
