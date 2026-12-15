package cmd

import (
	"fmt"
	"net"
	"strconv"

	"github.com/spf13/cobra"
)

var ingressListCmd = &cobra.Command{
	Use:   "list --name NAME",
	Short: "List the ingress rules",
	Long:  "List the namespace's ingress rules, one per line, as host_address:host_port -> port.",
	Args:  cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		ingress, err := client().Ingress()
		if err != nil {
			return err
		}

		for _, f := range ingress {
			fmt.Fprintf(cmd.OutOrStdout(), "%s -> %d\n", net.JoinHostPort(f.HostAddress, strconv.Itoa(int(f.HostPort))), f.Port)
		}

		return nil
	},
}

func init() {
	ingressCmd.AddCommand(ingressListCmd)
}
