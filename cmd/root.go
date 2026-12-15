// Package cmd is network-namespace's command line.
package cmd

import (
	"errors"
	"fmt"
	"os"

	"github.com/spf13/cobra"
)

var version = "dev"

var rootCmd = &cobra.Command{
	Use:           "network-namespace",
	Short:         "Run commands in their own network namespace, and route ports in and out of it",
	Long:          "Run commands in their own network namespace, without root, so each gets a private localhost and several can listen on the same port. Run a command with run, and route its ports with port while it runs.",
	SilenceErrors: true,
	SilenceUsage:  true,
	Version:       version,
}

// exitError is the exit status of the command run ran.
type exitError struct {
	code int
}

func (e *exitError) Error() string {
	return fmt.Sprintf("exit status %d", e.code)
}

// Execute runs the command line, and exits with a non-zero status if it fails: the status of the
// command run ran, if that's why it failed, and otherwise 125.
func Execute() {
	err := rootCmd.Execute()

	var exit *exitError
	if errors.As(err, &exit) {
		os.Exit(exit.code)
	} else if err != nil {
		fmt.Fprintln(os.Stderr, "network-namespace:", err)
		os.Exit(125)
	}
}
