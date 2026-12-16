package cmd

import (
	"github.com/spf13/cobra"

	"github.com/orianna-ai/network-namespace/internal/api"
	"github.com/orianna-ai/network-namespace/internal/client"
)

var getCmd = &cobra.Command{
	Use:   "get NAME",
	Short: "Print a network namespace as JSON",
	Long: `Print the running namespace NAME as JSON. routes, subnet and mtu are what it was
configured with, and configure -f takes them back. status is what's running: pid, address,
gateway, routes with the host ports inbound routes listen on, and listening_ports, the ports
commands inside listen on.`,
	Example: `  network-namespace get web | jq '.status.routes[].from_host.external_port // empty'`,
	Args:    cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		if err := api.ValidateName(args[0]); err != nil {
			return err
		}

		namespace, err := client.New(namespacesDir, args[0]).Get()
		if err != nil {
			return err
		}

		return printJSON(cmd.OutOrStdout(), namespace)
	},
}

func init() {
	rootCmd.AddCommand(getCmd)
}
