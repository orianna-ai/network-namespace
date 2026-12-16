package cmd

import (
	"github.com/spf13/cobra"

	"github.com/orianna-ai/network-namespace/internal/client"
)

// runCmd is what exec becomes on macOS, with the library loaded, to run its command through the
// library.
var runCmd = &cobra.Command{
	Use:                client.RunCommand + " PATH ARG0 [ARG...]",
	Hidden:             true,
	DisableFlagParsing: true,
	Args:               cobra.MinimumNArgs(2),
	RunE: func(_ *cobra.Command, args []string) error {
		err := client.Run(args[0], args[1:])

		return &exitError{code: err.Code, err: err}
	},
}

func init() {
	rootCmd.AddCommand(runCmd)
}
