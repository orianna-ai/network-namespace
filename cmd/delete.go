package cmd

import (
	"errors"

	"github.com/spf13/cobra"

	"github.com/orianna-ai/network-namespace/internal/control"
)

var deleteCmd = &cobra.Command{
	Use:   "delete NAME...",
	Short: "Delete network namespaces, and end everything in them",
	Args:  cobra.MinimumNArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		var errs []error

		for _, name := range args {
			errs = append(errs, control.NewClient(name).Delete())
		}

		return errors.Join(errs...)
	},
}

func init() {
	rootCmd.AddCommand(deleteCmd)
}
