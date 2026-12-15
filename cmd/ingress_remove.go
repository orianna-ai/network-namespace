package cmd

import (
	"fmt"
	"strconv"

	"github.com/spf13/cobra"
)

var ingressRemoveCmd = &cobra.Command{
	Use:   "remove --name NAME HOST_PORT",
	Short: "Remove an ingress rule",
	Long:  "Stop listening on a host port, and close the connections it carried.",
	Args:  cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		hostPort, err := strconv.ParseUint(args[0], 10, 16)
		if err != nil {
			return fmt.Errorf("%q isn't a port", args[0])
		}

		return client().RemoveIngress(uint16(hostPort))
	},
}

func init() {
	ingressCmd.AddCommand(ingressRemoveCmd)
}
