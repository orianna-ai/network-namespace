// Package cmd is network-namespace's command line.
package cmd

import (
	"fmt"
	"os"

	"github.com/spf13/cobra"
)

var version = "dev"

var rootCmd = &cobra.Command{
	Use:     "network-namespace",
	Version: version,
	Short:   "Run commands in their own network namespace, and route ports in and out of it",
	Long: `network-namespace runs a command in a network namespace of its own, without root: the
command and everything it starts get a private localhost, so two commands can listen on the same
port. They reach the internet through a user-space TCP/IP stack, and reach the host's ports and
the host reaches theirs only where you ask.`,
	SilenceUsage: true,
}

// Execute runs the command line.
func Execute() {
	if err := rootCmd.Execute(); err != nil {
		fmt.Fprintln(os.Stderr, "network-namespace:", err)
		os.Exit(125)
	}
}
