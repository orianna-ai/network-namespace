package cmd

import (
	"errors"

	"github.com/spf13/cobra"

	"github.com/orianna-ai/network-namespace/internal/client"
)

var deleteCmd = &cobra.Command{
	Use:   "delete NAME...",
	Short: "Delete network namespaces, and end everything in them",
	Long: `Delete each NAME: end every command running in it, close its routes, and wait
until it has stopped. Fails for a name that isn't running.`,
	Args: cobra.MinimumNArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		var errs []error

		for _, name := range args {
			errs = append(errs, client.New(namespacesDir, name).Delete())
		}

		return errors.Join(errs...)
	},
}

func init() {
	rootCmd.AddCommand(deleteCmd)
}
