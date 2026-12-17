//go:build linux

package cmd

import (
	"errors"
	"strconv"

	"github.com/spf13/cobra"

	"github.com/orianna-ai/network-namespace/internal/api"
	"github.com/orianna-ai/network-namespace/internal/client"
)

var (
	// createSubnet is create's --subnet.
	createSubnet string

	// createMTU is create's --mtu.
	createMTU int

	// createReplace is create's --replace.
	createReplace bool
)

// createCmd is the create command.
var createCmd = &cobra.Command{
	Use:   "create NAME [--subnet SUBNET] [--mtu MTU] [--replace]",
	Short: "Create a network namespace",
	Long: `Create the namespace NAME and start it in the background. create prints nothing on
success: get prints the namespace as JSON. A new namespace has no routes: add them with route. If
NAME is already running, create isn't an error: it leaves the namespace running as it is.
--replace deletes a running NAME first, with everything running in it, and creates it afresh.

--subnet is a private IPv4 subnet, from /8 to /29, inside 10.0.0.0/8, 172.16.0.0/12,
192.168.0.0/16 or 100.64.0.0/10, with no host bits set, as 10.8.0.0/24. --mtu is from 68 to
65520. Neither can change on a running namespace: delete it first.

Concurrent creates of one name are safe: one creates the namespace, and the others find it
running. With --replace, each concurrent create replaces the namespace the others created.`,
	DisableFlagsInUseLine: true,
	Example: `  network-namespace create web
  network-namespace create web --subnet 10.8.0.0/24
  network-namespace create web --replace`,
	Args: cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		name := args[0]
		if err := api.ValidateName(name); err != nil {
			return err
		}

		spec := api.NamespaceSpec{Subnet: createSubnet, MTU: createMTU}

		if err := spec.WithDefaults().Validate(); err != nil {
			return err
		}

		if createReplace {
			err := client.New(rootDir, name).Delete(cmd.Context())
			if err != nil && !errors.Is(err, client.ErrNotRunning) {
				return err
			}
		}

		_, err := client.Create(cmd.Context(), rootDir, name, spec)

		return err
	},
}

func init() {
	rootCmd.AddCommand(createCmd)

	flags := createCmd.Flags()
	flags.StringVar(&createSubnet, "subnet", "",
		"the private IPv4 `SUBNET` between the namespace and its gateway (default "+
			api.DefaultSubnet+")")
	flags.IntVar(&createMTU, "mtu", 0,
		"the `MTU` between the namespace and its gateway, from "+strconv.Itoa(api.MinMTU)+" to "+
			strconv.Itoa(api.MaxMTU)+" (default "+strconv.Itoa(api.DefaultMTU)+")")
	flags.BoolVar(&createReplace, "replace", false,
		"delete NAME first if it's running, and create it afresh")
}
