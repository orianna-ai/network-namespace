package cmd

import (
	"github.com/spf13/cobra"

	"github.com/orianna-ai/network-namespace/internal/client"
)

var execCmd = &cobra.Command{
	Use:   "exec NAME -- COMMAND [ARG...]",
	Short: "Run a command in a network namespace",
	Long:  "Run a command in a running network namespace, on this terminal's stdin, stdout and stderr, in this directory, with this environment, and exit with its exit status. Signals to exec are passed on to the command.",
	Args:  cobra.MinimumNArgs(2),
	RunE: func(cmd *cobra.Command, args []string) error {
		code, err := client.New(namespacesDir, args[0]).Exec(args[1:])
		if err != nil {
			return err
		}

		return &exitError{code: code}
	},
}

func init() {
	rootCmd.AddCommand(execCmd)
}
