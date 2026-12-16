//go:build linux || darwin

package cmd

import (
	"errors"
	"os"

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
	{
		"external-port",
		"the `PORT` outside: the host port for from-host and to-host, the destination port for " +
			"to-internet",
	},
	{"internal-port", "the `PORT` inside the namespace"},
	{
		"docker-host",
		"to-docker's Docker daemon, as `DOCKER_HOST` names one: unix:///PATH or tcp://HOST:PORT " +
			"(default $DOCKER_HOST, or " + api.DefaultDockerHost + ")",
	},
}

// routeListFields are the flags that add values to a route's list fields. Each can be given more
// than once.
var routeListFields = []routeField{
	{
		"blocked-cidr",
		"refuse connections to this range, a `CIDR` or an IP, even though it's on the internet, " +
			"e.g. a cluster's service range",
	},
	{
		"blocked-domain",
		"answer DNS queries for this `NAME`, and every name under it, with NXDOMAIN",
	},
}

var (
	// routeRemove is route's --remove.
	routeRemove bool

	// routeFile is route's -f: a file of the namespace as JSON, or - for stdin.
	routeFile string
)

// routeCmd is the route command.
var routeCmd = &cobra.Command{
	Use:   "route NAME (KIND [--FIELD VALUE]... [--remove] | -f FILE)",
	Short: "Add routes to a running network namespace, or remove routes from it",
	Long: `Add a route of the kind KIND to the running namespace NAME, or, with --remove, remove
the routes of that kind that have every field given. Then print the namespace as JSON. Commands
running in it keep running. get prints the routes as JSON, which -f takes back.

-f FILE is a namespace as JSON, in the form get prints, or - for stdin, and route adds its
routes. -f doesn't go with a KIND or --remove. To make the namespace exactly what a file says,
removing the routes it doesn't have, use replace. route doesn't create a namespace: create and
replace do.

Kinds and their fields:
  from-host --internal-port PORT [--external-port PORT] [--external-ip IP]
      Listen on the host's --external-port, on --external-ip (127.0.0.1 by default; 0.0.0.0 for
      every address), and carry each connection to --internal-port inside. Without
      --external-port, it takes a free port, which get shows.
  to-internet [--external-port PORT] [--blocked-cidr CIDR]... [--blocked-domain NAME]...
      Reach public addresses, on every port or only --external-port, and the host's DNS
      resolvers, but not the host's own addresses, nor the ranges that aren't on the internet
      (private, link-local, special-purpose), nor the --blocked-cidr ranges; --remove one to
      reach it. In JSON, blocked_cidrs is the whole list: [] blocks none, and leaving it out
      blocks the ranges that aren't on the internet.
      DNS queries over UDP for a --blocked-domain, or a name under it, get NXDOMAIN; a command
      that uses an IP, its own resolver, DNS over TCP or HTTPS gets past that, so pair it with
      --blocked-cidr where that matters.
      Blocks apply to commands exec runs, not to Docker containers, and a block on the route for
      every port doesn't cover a route for one port.
  to-host [--internal-port PORT [--external-port PORT]]
      Reach the host's localhost, on every port or only one. TCP to 127.0.0.1:--internal-port
      inside reaches the host's --external-port (the same port by default), unless a command
      inside listens on it. TCP and UDP to status.gateway_ip reach the host too, as do other
      namespaces' from-host ports and Docker's published ports.
  to-docker [--docker-host DOCKER_HOST] [--external-ip IP] [--internal-port PORT]
      Use a Docker daemon, at DOCKER_HOST inside, on --internal-port (2375 by default).
      --docker-host is the daemon, written as DOCKER_HOST is: unix:///var/run/docker.sock or
      tcp://127.0.0.1:2375, route's own DOCKER_HOST by default, or unix:///var/run/docker.sock.
      Containers publish their ports on --external-ip, a loopback address other than 127.0.0.1,
      a free one by default, which get shows. Those ports reach localhost inside. Removing the
      route, or giving it another --docker-host, removes the containers, volumes and networks the
      namespace created on its daemon.
A GKE cluster's service range is public address space: block it with --blocked-cidr. The host's
DNS resolvers stay reachable on port 53 whatever is blocked.

A kind's key fields say which route it is, and its other fields are settings: from-host's key is
all three of its fields, to-internet's --external-port, to-host's --internal-port, and to-docker
has none, as a namespace has one. Adding a route whose key a route has updates that route's
settings: a value given replaces the old one, and list values are added. A from-host route on a
host port the namespace already listens on replaces that route. A from-host route on a host port
something else uses is an error, and changes nothing.

--remove with only key fields, or none, removes the routes of the kind that have them. With list
values, it removes just those values, and the route stays. A setting given with --remove that the
route doesn't have is an error. A from-host route whose host port was picked matches that port
too. It's an error if no route matches.

Ports are from 1 to 65535: leave a port's flag out for any port, or a free one.

Inbound routes that stay keep their host ports and connections, and removed ones close theirs.
Outbound changes apply to new connections; UDP flows last up to 10 minutes. Refused connections
fail at once, and are logged to the namespace's log once a minute for each destination.

The route to Docker passes requests to the daemon at --docker-host, except that: containers,
volumes and networks created inside are labelled network-namespace.name=NAME, and delete removes
them; TCP ports containers publish on a wildcard or loopback address, or with -P, are published on
--external-ip instead and reach localhost inside; publishing on another address, --network host,
another container's network and swarm services are refused. A namespace has at most one route to
Docker, and locks its --external-ip while it uses it. Ports of its running containers stay
forwarded across restarts of the containers and of the daemon.

On macOS, a library each command loads keeps the routes, not the kernel: they keep namespaces'
ports apart, but don't limit what commands reach, and a program that doesn't load the library,
such as one under /usr/bin, isn't held to them. --blocked-domain isn't supported there, and
to-docker's containers publish on the namespace's own address, the only --external-ip it takes.`,
	DisableFlagsInUseLine: true,
	Example: `  network-namespace route web from-host --internal-port 3000 --external-port 32001
  network-namespace route web to-internet
  network-namespace route web to-internet --blocked-cidr 34.118.224.0/20   # add a block
  network-namespace route web to-internet --blocked-cidr 34.118.224.0/20 --remove
                                                     # remove the block, keep the route
  network-namespace route web to-internet --blocked-cidr 10.0.0.0/8 --remove
                                                     # reach a private range blocked by default
  network-namespace route web to-internet --blocked-domain metadata.google.internal
  network-namespace route web to-host --internal-port 5432 --external-port 15432
  network-namespace route web to-host --internal-port 5432 --external-port 25432   # remap it
  network-namespace route web to-docker
  network-namespace route web to-docker --external-ip 127.0.0.5   # update its settings
  network-namespace route web to-internet --remove
  network-namespace route web -f routes.json`,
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
		"remove the routes of the kind that have the key fields given, or just the list "+
			"values given")
	flags.StringVarP(&routeFile, "filename", "f", "",
		"a namespace as JSON in `FILE`, or - for stdin")
}

// routeOne adds the route KIND [--FIELD VALUE]... to the namespace, or removes the routes it
// matches.
func routeOne(cmd *cobra.Command, args []string) (api.Namespace, error) {
	if len(args) != 2 {
		return api.Namespace{}, errors.New("give a KIND, or -f FILE")
	}

	route, err := parseRoute(cmd, args[1])
	if err != nil {
		return api.Namespace{}, err
	}

	c := client.New(rootDir, args[0])
	if routeRemove {
		return c.RemoveRoutes(cmd.Context(), route)
	}

	spec := api.NamespaceSpec{Routes: []api.Route{route.AlsoBlockingDefaults()}}

	return c.AddRoutes(cmd.Context(), spec.WithDockerHost(os.Getenv("DOCKER_HOST")))
}

// routeFromFile adds -f's routes to the namespace.
func routeFromFile(cmd *cobra.Command, args []string) (api.Namespace, error) {
	if len(args) != 1 || routeRemove || len(changedFields(cmd)) > 0 {
		return api.Namespace{}, errors.New("give -f or a KIND, not both, and -f without --remove")
	}

	spec, err := readSpec(routeFile, args[0], cmd.InOrStdin())
	if err != nil {
		return api.Namespace{}, err
	}

	spec = spec.WithDockerHost(os.Getenv("DOCKER_HOST"))

	return client.New(rootDir, args[0]).AddRoutes(cmd.Context(), spec)
}

// parseRoute is the route of the kind `kind` that the field flags given on the command line
// describe.
func parseRoute(cmd *cobra.Command, kind string) (api.Route, error) {
	route, err := api.NewRoute(kind)
	if err != nil {
		return api.Route{}, err
	}

	for _, field := range changedFields(cmd) {
		if err := route.Set(field[0], field[1]); err != nil {
			return api.Route{}, err
		}
	}

	return route, nil
}

// changedFields are the field flags given on the command line, as name and value pairs.
func changedFields(cmd *cobra.Command) [][2]string {
	var fields [][2]string

	for _, field := range routeFields {
		if flag := cmd.Flags().Lookup(field.name); flag.Changed {
			fields = append(fields, [2]string{field.name, flag.Value.String()})
		}
	}

	for _, field := range routeListFields {
		values, _ := cmd.Flags().GetStringArray(field.name)
		for _, value := range values {
			fields = append(fields, [2]string{field.name, value})
		}
	}

	return fields
}
