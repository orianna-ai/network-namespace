package cmd

import (
	"errors"

	"github.com/spf13/cobra"

	"github.com/orianna-ai/network-namespace/internal/api"
	"github.com/orianna-ai/network-namespace/internal/client"
)

// routeField is a flag that sets a field of a route.
type routeField struct {
	// name is the flag's name, without its dashes.
	name string

	// usage is the flag's help.
	usage string
}

// routeFields are the flags that set a route's fields, in the order help lists them.
var routeFields = []routeField{
	{"external-ip", "the host `IP` from-host listens on, or Docker publishes on"},
	{"external-port", "the host `PORT`"},
	{"internal-port", "the `PORT` inside the namespace"},
	{"external-address", "to-docker's Docker daemon, as `HOST:PORT` (default 127.0.0.1:2375)"},
}

// routeListFields are the flags that add to a route's list fields, which can be given more than
// once.
var routeListFields = []routeField{
	{"exclude-cidr", "an address range, as a `CIDR` or an IP, that to-internet doesn't reach"},
}

var (
	// routeRemove is route's --remove.
	routeRemove bool

	// routeFile is route's -f: a file of the namespace as JSON, or - for stdin.
	routeFile string

	// routeOverwrite is route's --overwrite.
	routeOverwrite bool
)

// routeCmd is the route command.
var routeCmd = &cobra.Command{
	Use:   "route NAME (KIND [--FIELD VALUE]... [--remove] | -f FILE [--overwrite])",
	Short: "Add routes to a running network namespace, or remove routes from it",
	Long: `Add a route of the kind KIND to the running namespace NAME, or, with --remove, remove
the routes of that kind that have every field given. Then print the namespace as JSON. Commands
running in it keep running. list shows routes in the same form this command takes them.

-f FILE is a namespace as JSON, in the form get prints, or - for stdin. route adds its routes, or,
with --overwrite, replaces all of the namespace's routes with them. -f doesn't go with a KIND or
--remove. route doesn't create a namespace: create does.

Kinds and their fields:
  from-host --internal-port PORT [--external-port PORT] [--external-ip IP]
      Listen on the host's --external-port, on --external-ip (127.0.0.1 by default; 0.0.0.0 for
      every address), and carry each connection to --internal-port inside. Without
      --external-port, it takes a free port, which status.routes shows.
  to-internet [--external-port PORT] [--exclude-cidr CIDR]...
      Reach public addresses, on every port or only --external-port, and the host's DNS
      resolvers, but no address in an --exclude-cidr range. The host's own addresses aren't
      public. A Kubernetes cluster's service range can be public: exclude it.
  to-host [--internal-port PORT [--external-port PORT]]
      Reach the host's localhost, on every port or only one. TCP to 127.0.0.1:--internal-port
      inside reaches the host's --external-port (the same port by default), unless a command
      inside listens on it. TCP and UDP to status.gateway reach the host too, as do other
      namespaces' from-host ports and Docker's published ports.
  to-docker --external-ip IP [--external-address HOST:PORT] [--internal-port PORT]
      Use the host's Docker daemon, at DOCKER_HOST inside, on --internal-port (2375 by default).
      Containers publish their ports on --external-ip, a loopback address other than 127.0.0.1,
      and those ports reach localhost inside.
Private (RFC 1918), link-local and special-purpose addresses, such as the cloud's metadata
server, are never reachable. Everything else is the internet, a GKE cluster's service range too.

Adding a route the namespace has changes nothing. A from-host route on a host port the namespace
already listens on replaces that route, and a to-docker route replaces the one it has. A
from-host route on a host port something else uses is an error, and changes nothing.

--remove with no fields removes every route of the kind. A from-host route whose host port was
picked matches that port too. It's an error if no route matches.

Ports are from 1 to 65535: leave a port's flag out for any port, or a free one.

Inbound routes that stay keep their host ports and connections, and removed ones close theirs.
Outbound changes apply to new connections; UDP flows last up to 10 minutes. Refused connections
fail at once, and are logged to the namespace's log once a minute for each destination.

The route to Docker passes requests to the host's daemon, except that: containers, volumes and
networks created inside are labelled network-namespace.name=NAME, and delete removes them; TCP
ports containers publish on a wildcard or loopback address, or with -P, are published on
--external-ip instead and reach localhost inside; publishing on another address, --network host,
another container's network and swarm services are refused. A namespace has at most one route to
Docker, and locks its --external-ip while it uses it. Ports of its running containers stay
forwarded across restarts of the containers and of the daemon.`,
	DisableFlagsInUseLine: true,
	Example: `  network-namespace route web from-host --internal-port 3000 --external-port 32001
  network-namespace route web to-internet
  network-namespace route web to-host --internal-port 5432 --external-port 15432
  network-namespace route web to-docker --external-ip 127.0.0.2
  network-namespace route web to-internet --remove
  network-namespace get web | jq 'del(.routes[] | select(.to_internet))' |
    network-namespace route web -f - --overwrite`,
	Args: cobra.RangeArgs(1, 2),
	RunE: func(cmd *cobra.Command, args []string) error {
		name := args[0]
		if err := api.ValidateName(name); err != nil {
			return err
		}

		var (
			namespace api.Namespace
			err       error
		)

		if routeFile != "" {
			namespace, err = routeFromFile(cmd, args)
		} else {
			namespace, err = routeOne(cmd, args)
		}

		if err != nil {
			return err
		}

		return printJSON(cmd.OutOrStdout(), namespace)
	},
}

func init() {
	rootCmd.AddCommand(routeCmd)

	flags := routeCmd.Flags()
	for _, field := range routeFields {
		flags.String(field.name, "", field.usage)
	}

	for _, field := range routeListFields {
		flags.StringArray(field.name, nil, field.usage)
	}

	flags.BoolVar(&routeRemove, "remove", false,
		"remove the routes of the kind that have every field given, instead of adding one")
	flags.StringVarP(&routeFile, "filename", "f", "",
		"a namespace as JSON in `FILE`, or - for stdin")
	flags.BoolVar(&routeOverwrite, "overwrite", false,
		"replace the namespace's routes with -f's, instead of adding them")
}

// routeOne adds the route KIND [--FIELD VALUE]... to the namespace, or removes the routes it
// matches.
func routeOne(cmd *cobra.Command, args []string) (api.Namespace, error) {
	if len(args) != 2 || routeOverwrite {
		return api.Namespace{}, errors.New("give a KIND, or -f with --overwrite")
	}

	route, err := api.ParseRoute(append([]string{args[1]}, changedFields(cmd)...))
	if err != nil {
		return api.Namespace{}, err
	}

	c := client.New(namespacesDir, args[0])
	if routeRemove {
		return c.RemoveRoutes(cmd.Context(), route)
	}

	return c.Add(cmd.Context(), api.NamespaceSpec{Routes: []api.Route{route}})
}

// routeFromFile adds -f's routes to the namespace, or replaces its routes with them.
func routeFromFile(cmd *cobra.Command, args []string) (api.Namespace, error) {
	if len(args) != 1 || routeRemove || len(changedFields(cmd)) > 0 {
		return api.Namespace{}, errors.New("give -f or a KIND, not both, and -f without --remove")
	}

	spec, err := api.ReadSpec(routeFile, args[0], cmd.InOrStdin())
	if err != nil {
		return api.Namespace{}, err
	}

	c := client.New(namespacesDir, args[0])
	if routeOverwrite {
		return c.Update(cmd.Context(), spec)
	}

	return c.Add(cmd.Context(), spec)
}

// changedFields are the field flags given on the command line, as --name VALUE pairs.
func changedFields(cmd *cobra.Command) []string {
	var args []string

	for _, field := range routeFields {
		if flag := cmd.Flags().Lookup(field.name); flag.Changed {
			args = append(args, "--"+field.name, flag.Value.String())
		}
	}

	for _, field := range routeListFields {
		values, _ := cmd.Flags().GetStringArray(field.name)
		for _, value := range values {
			args = append(args, "--"+field.name, value)
		}
	}

	return args
}
