//go:build linux

package cmd

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/orianna-ai/network-namespace/internal/api"
	"github.com/orianna-ai/network-namespace/internal/client"
)

var (
	// portTimeout is port's --timeout: how long to wait for a from-host route for every port to
	// map the port, or 0 not to wait.
	portTimeout time.Duration

	// portJSON is port's --json.
	portJSON bool
)

// portCmd is the port command.
var portCmd = &cobra.Command{
	Use:   "port NAME [KIND PORT[/tcp]] [--timeout DURATION] [--json]",
	Short: "Print the address that reaches a port through a network namespace's routes",
	Long: `Print the address a client on one side of the running namespace NAME dials to reach a
server on the other side, as the namespace's routes map it, as docker port does. port only
reads the routes, as get's status.routes shows them: it never adds or changes one.

  port NAME from-host PORT[/tcp] [--timeout DURATION]
      For a server listening on PORT inside, print the host address that reaches it, as IP:PORT,
      one line for each from-host route that carries PORT: the route's --external-ip (127.0.0.1
      by default) and its host port, such as 127.0.0.1:49153. A from-host route for every port
      maps PORT only while it listens inside. Without --timeout, port fails at once if no route
      maps PORT. With --timeout, if a from-host route for every port could map it, port waits up
      to DURATION for PORT to listen inside, as wait --listening-tcp-port does, then prints its
      address.
  port NAME to-host PORT[/tcp]
      For a server listening on the host's localhost on PORT, print the address commands inside
      dial to reach it, one line for each to-host route that reaches PORT: 127.0.0.1:INTERNAL
      for a route with --internal-port INTERNAL --external-port PORT, and 127.0.0.1:PORT for a
      route for PORT that doesn't remap it, or for a route for every port, unless a route for
      PORT inside takes that port over. Of two routes for the same port inside, the first by
      name carries it, so only its mapping is printed. 127.0.0.1 on the port inside reaches
      something inside rather than the host if a command listens on it, if a to-docker route
      serves its Docker API on it, and on port 53 it may reach DNS, if the host's resolver is on
      127.0.0.1. So for those, and port 53 always, port prints status.gateway_ip in its place,
      as 192.168.127.1:15432, which reaches the host on the same port. to-host routes map their
      ports as soon as they're added, so there's nothing to wait for: --timeout is an error.
  port NAME
      Print every mapping the routes make, one per line, sorted by kind, port and address:
        from-host 3000/tcp -> 127.0.0.1:49153   the host reaches port 3000 inside at this address
        to-host 5432/tcp <- 127.0.0.1:15432     commands inside reach the host's port 5432 here
      A from-host route for every port shows the ports it forwards now: those listening inside.
      A to-host route for every port maps each host port to the same port inside, too many to
      list, so it shows nothing here: port NAME to-host PORT answers for it. --timeout is an
      error.

PORT is from 1 to 65535, written PORT or PORT/tcp. Routes carry TCP only, so another protocol,
such as 53/udp, is an error. --timeout is a duration such as 30s or 2m, and must be positive.

--json prints, for each form, a JSON array of the mappings in place of lines, sorted the same
way, and [] if a listing has none:

  [
    {
      "kind": "from-host",
      "port": 3000,
      "protocol": "tcp",
      "address": "127.0.0.1:49153"
    }
  ]

kind is from-host or to-host. port is the port the server listens on: inside for from-host, on
the host for to-host. protocol is always tcp. address is the IP:PORT to dial from the other
side: on the host for from-host, inside for to-host; an IPv6 address is in brackets, as
[::1]:49153.

Exit status:
  0    printed the mappings; with KIND PORT, at least one
  1    --timeout passed before PORT listened inside; stderr says so
  125  no route maps PORT (stderr says what to add or pass), NAME isn't running, or the
       arguments are wrong`,
	DisableFlagsInUseLine: true,
	Example: `  network-namespace port web from-host 3000      # 127.0.0.1:49153
  network-namespace route web from-host          # every port inside, each on a free host port
  network-namespace exec web -- npm run dev &
  network-namespace port web from-host 3000/tcp --timeout 60s
  network-namespace port web to-host 5432        # 127.0.0.1:15432
  network-namespace port web                     # every mapping, one per line
  network-namespace port web --json`,
	Args: cobra.RangeArgs(1, 3),
	RunE: func(cmd *cobra.Command, args []string) error {
		if err := api.ValidateName(args[0]); err != nil {
			return err
		}

		if err := checkPortTimeout(cmd, args); err != nil {
			return err
		}

		if len(args) == 1 {
			return listPorts(cmd, args[0])
		}

		if len(args) != 3 {
			return errors.New("give KIND and PORT together, as from-host 3000, or neither")
		}

		return findPort(cmd, args[0], args[1], args[2])
	},
}

func init() {
	rootCmd.AddCommand(portCmd)

	flags := portCmd.Flags()
	flags.DurationVar(&portTimeout, "timeout", 0,
		"with from-host, wait up to `DURATION`, such as 30s or 2m, for PORT to be mapped")
	flags.BoolVar(&portJSON, "json", false, "print a JSON array of mappings in place of lines")
}

// checkPortTimeout checks that --timeout, if given, is positive and comes with from-host PORT.
func checkPortTimeout(cmd *cobra.Command, args []string) error {
	switch {
	case !cmd.Flags().Changed("timeout"):
		return nil
	case portTimeout <= 0:
		return fmt.Errorf("--timeout %s isn't positive", portTimeout)
	case len(args) != 3 || args[1] != api.PortKindFromHost:
		return errors.New("--timeout waits for from-host PORT alone: " +
			"to-host routes map their ports as soon as they're added")
	default:
		return nil
	}
}

// listPorts prints every mapping the routes of the namespace `name` make.
func listPorts(cmd *cobra.Command, name string) error {
	namespace, err := client.New(rootDir, name).Get(cmd.Context())
	if err != nil {
		return err
	}

	mappings := api.PortMappings(statusOf(namespace))

	return printPorts(cmd.OutOrStdout(), mappings, api.PortMapping.String)
}

// findPort prints the addresses that reach `port`, as PORT[/tcp] gives it, through the routes of
// the kind `kind` of the namespace `name`.
func findPort(cmd *cobra.Command, name, kind, port string) error {
	if kind != api.PortKindFromHost && kind != api.PortKindToHost {
		return fmt.Errorf("%q isn't a kind port answers for: use %s or %s", kind,
			api.PortKindFromHost, api.PortKindToHost)
	}

	number, err := parsePortProtocol(port)
	if err != nil {
		return err
	}

	mappings, err := findMappings(cmd.Context(), name, kind, number)
	if err != nil {
		return err
	}

	return printPorts(cmd.OutOrStdout(), mappings, func(m api.PortMapping) string {
		return m.Address
	})
}

// findMappings are the mappings of the kind `kind` for `port` in the namespace `name`. If there
// are none, it waits up to --timeout for a from-host route for every port to map `port`, and is
// otherwise an error that says what to add or pass.
func findMappings(ctx context.Context, name, kind string, port uint16) ([]api.PortMapping, error) {
	c := client.New(rootDir, name)

	namespace, err := c.Get(ctx)
	if err != nil {
		return nil, err
	}

	if found := api.FindPortMappings(statusOf(namespace), kind, port); len(found) > 0 {
		return found, nil
	}

	switch {
	case kind == api.PortKindToHost:
		return nil, fmt.Errorf("no to-host route reaches host port %d from %s: add one with "+
			"\"network-namespace route %s to-host --internal-port %d\"", port, name, name, port)
	case !everyPortFromHost(namespace):
		return nil, noFromHostRoute(name, port)
	case portTimeout == 0:
		return nil, fmt.Errorf("nothing listens on port %d inside %s yet, so its from-host "+
			"route for every port doesn't map it: pass --timeout to wait until it does",
			port, name)
	}

	if err := waitFor(ctx, name, []uint16{port}, portTimeout); err != nil {
		return nil, err
	}

	if namespace, err = c.Get(ctx); err != nil {
		return nil, err
	}

	if found := api.FindPortMappings(statusOf(namespace), kind, port); len(found) > 0 {
		return found, nil
	}

	return nil, noFromHostRoute(name, port)
}

// noFromHostRoute is the error that no from-host route of the namespace `name` maps `port`.
func noFromHostRoute(name string, port uint16) error {
	return fmt.Errorf("no from-host route maps port %d inside %s: add one with "+
		"\"network-namespace route %s from-host --internal-port %d\", or "+
		"\"network-namespace route %s from-host\" for every port and pass --timeout",
		port, name, name, port, name)
}

// everyPortFromHost reports whether `namespace` has a from-host route for every port.
func everyPortFromHost(namespace api.Namespace) bool {
	for _, route := range namespace.Routes {
		if route.FromHost != nil && route.FromHost.EveryPort() {
			return true
		}
	}

	return false
}

// statusOf is what `namespace` is while it runs, or nothing if get gave no status.
func statusOf(namespace api.Namespace) api.NamespaceStatus {
	if namespace.Status == nil {
		return api.NamespaceStatus{}
	}

	return *namespace.Status
}

// printPorts prints `mappings` to `w` as a JSON array with --json, and otherwise each on a line of
// its own, as `line` writes it.
func printPorts(w io.Writer, mappings []api.PortMapping, line func(api.PortMapping) string) error {
	if portJSON {
		return printJSON(w, mappings)
	}

	for _, mapping := range mappings {
		if _, err := fmt.Fprintln(w, line(mapping)); err != nil {
			return err
		}
	}

	return nil
}

// parsePortProtocol is the port `value` gives as PORT or PORT/tcp, from 1 to 65535.
func parsePortProtocol(value string) (uint16, error) {
	number, protocol, hasProtocol := strings.Cut(value, "/")
	if hasProtocol && protocol != "tcp" {
		return 0, fmt.Errorf("%q: routes carry TCP only, so give PORT or PORT/tcp", value)
	}

	port, err := strconv.ParseUint(number, 10, 16)
	if err != nil || port == 0 {
		return 0, fmt.Errorf("%q isn't a port from 1 to 65535, as PORT or PORT/tcp", value)
	}

	return uint16(port), nil
}
