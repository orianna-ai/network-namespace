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
	Use:   "configure NAME [flags]",
	Short: "Create a network namespace, or add routes to a running one",
	Long: `Create the namespace NAME if it isn't running, or add routes to it if it is, and
print it as JSON. Commands running in it keep running.

Routes:
  --inbound [[EXTERNAL_IP:]EXTERNAL_PORT:]INTERNAL_PORT
      Listen on EXTERNAL_PORT on the host, on EXTERNAL_IP or every address, and carry each
      connection to INTERNAL_PORT inside. A lone port is the same port on both sides.
      EXTERNAL_PORT 0 takes a free port, which status.routes shows.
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

On a running namespace:
  - A route it already has stays as it is, so configuring it twice the same way changes nothing.
  - An inbound route on a host port it already listens on replaces that route, and a route to
    Docker replaces the one it has. Other routes are added.
  - --overwrite replaces all its routes with the ones given, which is how routes are removed.
  - --subnet and --mtu can't change: delete the namespace first.
Inbound routes that stay keep their host ports and connections. Outbound changes apply to new
connections.

-f takes a namespace as JSON, as get prints it, ignoring status. Its routes count as given.`,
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

		process := exec.Command(self, daemonCommand, name, string(specJSON))
		process.Stdout, process.Stderr = logFile, logFile
		process.SysProcAttr = &syscall.SysProcAttr{Setsid: true}

		if err := process.Start(); err != nil {
			return err
		}

		exited := make(chan struct{})

		go func() {
			_ = process.Wait()

			close(exited)
		}()

		deadline := time.After(30 * time.Second)

		for {
			select {
			case <-exited:
				out, _ := os.ReadFile(api.LogPath(namespacesDir, name))
				return fmt.Errorf("%s failed to start: %s", name, strings.TrimSpace(string(out)))
			case <-deadline:
				_ = process.Process.Kill()

				return fmt.Errorf(
					"%s didn't start within 30s; see %s",
					name,
					api.LogPath(namespacesDir, name),
				)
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
	flags.StringVarP(&configureFile, "filename", "f", "", "a namespace as JSON, or - for stdin")
	flags.StringArrayVar(&configureInbound, "inbound", nil, "a route in; repeat for more")
	flags.StringSliceVar(&configureOutbound, "outbound", nil, "a route out; repeat for more")
	flags.StringVar(&configureSubnet, "subnet", "",
		"the IPv4 subnet between the namespace and its gateway (default "+api.DefaultSubnet+")")
	flags.IntVar(&configureMTU, "mtu", 0,
		"the MTU between the namespace and its gateway (default "+strconv.Itoa(api.DefaultMTU)+")")
	flags.BoolVar(&configureOverwrite, "overwrite", false,
		"replace a running namespace's routes with the ones given, instead of adding them")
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
