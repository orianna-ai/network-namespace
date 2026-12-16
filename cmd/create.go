//go:build linux

package cmd

import (
	"cmp"
	"os"
	"strconv"

	"github.com/spf13/cobra"

	"github.com/orianna-ai/network-namespace/internal/api"
	"github.com/orianna-ai/network-namespace/internal/client"
)

var (
	// createFile is create's -f: a file of the namespace as JSON, or - for stdin.
	createFile string

	// createSubnet is create's --subnet.
	createSubnet string

	// createMTU is create's --mtu.
	createMTU int
)

// createCmd is the create command.
var createCmd = &cobra.Command{
	Use:   "create NAME [-f FILE] [--subnet SUBNET] [--mtu MTU]",
	Short: "Create a network namespace",
	Long: `Create the namespace NAME and print it as JSON. A new namespace has no routes: add
them with route, or give them here with -f. If NAME is already running, create isn't an error: it
leaves the namespace running and adds -f's routes to it, each in place of the route of its name.

-f FILE is a namespace as JSON, in the form get prints, or - for stdin. Its routes, subnet and mtu
are used, and its name, if given, must be NAME. status is ignored.

--subnet is a private IPv4 subnet, from /8 to /29, inside 10.0.0.0/8, 172.16.0.0/12,
192.168.0.0/16 or 100.64.0.0/10, with no host bits set, as 10.8.0.0/24. --mtu is from 68 to
65520. Neither can change on a running namespace: delete it first.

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
			if spec, err = readSpec(createFile, name, cmd.InOrStdin()); err != nil {
				return err
			}
		}

		spec = spec.WithDockerHost(os.Getenv("DOCKER_HOST"))
		spec.Subnet = cmp.Or(createSubnet, spec.Subnet)
		spec.MTU = cmp.Or(createMTU, spec.MTU)

		if err := spec.WithDefaults().Validate(); err != nil {
			return err
		}

		namespace, err := client.Create(cmd.Context(), rootDir, name, spec)
		if err != nil {
			return err
		}

		return printJSON(cmd.OutOrStdout(), namespace)
	},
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
