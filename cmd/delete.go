//go:build linux

package cmd

import (
	"context"
	"errors"
	"slices"

	"github.com/spf13/cobra"

	"github.com/orianna-ai/network-namespace/internal/api"
	"github.com/orianna-ai/network-namespace/internal/client"
)

// deleteIgnoreNotFound is delete's --ignore-not-found.
var deleteIgnoreNotFound bool

// deleteCmd is the delete command.
var deleteCmd = &cobra.Command{
	Use:   "delete NAME... [--ignore-not-found]",
	Short: "Delete network namespaces, and end everything in them",
	Long: `Delete each NAME: end every command running in it, close its routes, remove
the containers, volumes and networks created through its route to Docker, wait until it has
stopped, and remove its folder, ~/.network-namespace/namespace/NAME, with its log. A namespace
that ended on its own keeps its folder and log, for debugging. delete prints nothing on success.

A name that isn't running is an error, reported after the others are deleted, and delete exits
125. With --ignore-not-found, such a name counts as deleted instead, so delete exits 0 if every
other name was deleted; any other failure, such as a namespace that doesn't end in time, is still
an error. A name given twice is deleted once.`,
	DisableFlagsInUseLine: true,
	Example: `  network-namespace delete web
  network-namespace delete web api
  network-namespace delete web --ignore-not-found   # in a cleanup that may run twice`,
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
				errs = append(errs, deleteNamespace(cmd.Context(), name))
			}
		}

		return errors.Join(errs...)
	},
}

func init() {
	rootCmd.AddCommand(deleteCmd)

	deleteCmd.Flags().BoolVar(&deleteIgnoreNotFound, "ignore-not-found", false,
		"treat a NAME that isn't running as deleted, and exit 0 for it")
}

// deleteNamespace deletes the namespace `name`, and with --ignore-not-found counts it as deleted if
// it isn't running.
func deleteNamespace(ctx context.Context, name string) error {
	err := client.New(rootDir, name).Delete(ctx)
	if deleteIgnoreNotFound && errors.Is(err, client.ErrNotRunning) {
		return nil
	}

	return err
}
