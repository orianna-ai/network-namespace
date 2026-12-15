package cmd

import (
	"fmt"

	"github.com/spf13/cobra"
)

var ingressAddCmd = &cobra.Command{
	Use:   "add --name NAME [[HOST_ADDRESS:]HOST_PORT:]PORT",
	Short: "Carry a host port to a port inside",
	Long:  "Listen on a host port, on every address unless one is given, and carry each connection to a port on localhost inside the namespace, then print the host port. A host port of 0 picks a free one, and a lone port is carried from the same host port.",
	Args:  cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		request, err := parseIngress(args[0])
		if err != nil {
			return err
		}

		ingress, err := client().AddIngress(request)
		if err != nil {
			return err
		}

		fmt.Fprintln(cmd.OutOrStdout(), ingress.HostPort)

		return nil
	},
}

func init() {
	ingressCmd.AddCommand(ingressAddCmd)
}
