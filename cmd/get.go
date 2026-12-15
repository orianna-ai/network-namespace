package cmd

import (
	"github.com/spf13/cobra"

	"github.com/orianna-ai/network-namespace/internal/client"
)

var getCmd = &cobra.Command{
	Use:   "get NAME",
	Short: "Print a network namespace as JSON",
	Long:  "Print a network namespace as JSON: its spec, which configure takes back, and its status, with the host ports its inbound routes listen on and the ports commands inside listen on.",
	Args:  cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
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
