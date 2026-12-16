//go:build linux || darwin

package cmd

import (
	"errors"
	"slices"

	"github.com/spf13/cobra"

	"github.com/orianna-ai/network-namespace/internal/api"
	"github.com/orianna-ai/network-namespace/internal/client"
)

// deleteCmd is the delete command.
var deleteCmd = &cobra.Command{
	Use:   "delete NAME...",
	Short: "Delete network namespaces, and end everything in them",
	Long: `Delete each NAME: end every command running in it, close its routes, remove
the containers, volumes and networks created through its route to Docker, wait until it has
stopped, and remove its folder, ~/.network-namespace/namespace/NAME, with its log. A namespace
that ended on its own keeps its folder and log, for debugging. A name that isn't running is an
error, reported after the others are deleted. A name given twice is deleted once.`,
	DisableFlagsInUseLine: true,
	Example: `  network-namespace delete web
  network-namespace delete web api`,
	Args: cobra.MinimumNArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		for _, name := range args {
			if err := api.ValidateName(name); err != nil {
				return err
			}
		}

		var errs []error

		for i, name := range args {
			if !slices.Contains(args[:i], name) {
				errs = append(errs, client.New(namespacesDir, name).Delete(cmd.Context()))
			}
		}

		return errors.Join(errs...)
	},
}

func init() {
	rootCmd.AddCommand(deleteCmd)
}
