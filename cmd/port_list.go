package cmd

import (
	"fmt"

	"github.com/spf13/cobra"
)

var portListCmd = &cobra.Command{
	Use:   "list --name NAME",
	Short: "List the ports the command listens on",
	Long:  "List the ports the namespace's command listens on inside, one per line, leaving out the namespace's own reverses.",
	Args:  cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		ports, err := client().Ports()
		if err != nil {
			return err
		}

		for _, port := range ports {
			fmt.Fprintln(cmd.OutOrStdout(), port)
		}

		return nil
	},
}

func init() {
	portCmd.AddCommand(portListCmd)
}
