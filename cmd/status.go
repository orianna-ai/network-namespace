package cmd

import (
	"encoding/json"

	"github.com/spf13/cobra"

	"github.com/orianna-ai/network-namespace/internal/control"
)

var statusName string

var statusCmd = &cobra.Command{
	Use:   "status --name NAME",
	Short: "Describe a running namespace",
	Long:  "Print a running namespace's process, address, egress, ingress rules and the ports its command listens on, as JSON.",
	Args:  cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		status, err := control.NewClient(control.SocketPath(statusName)).Status()
		if err != nil {
			return err
		}

		encoder := json.NewEncoder(cmd.OutOrStdout())
		encoder.SetIndent("", "  ")

		return encoder.Encode(status)
	},
}

func init() {
	rootCmd.AddCommand(statusCmd)

	statusCmd.Flags().StringVar(&statusName, "name", "", "the namespace's name, as given to run --name")

	cobra.CheckErr(statusCmd.MarkFlagRequired("name"))
}
