// Package cmd is network-namespace's command line.
package cmd

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/spf13/cobra"
)

// namespacesDir is where namespaces serve their APIs and write their logs.
var namespacesDir = func() string {
	home, err := os.UserHomeDir()
	cobra.CheckErr(err)

	return filepath.Join(home, ".network-namespace")
}()

var version = "dev"

var rootCmd = &cobra.Command{
	Use:   "network-namespace",
	Short: "Run commands in network namespaces of their own, with routes in and out",
	Long: `Give commands a private localhost, without root. Commands in different namespaces
can listen on the same port, and routes decide what reaches them and what they reach: with no
routes, nothing gets in or out.

Create a namespace with configure and run commands in it with exec. A namespace runs in the
background until it's deleted, and doesn't survive a reboot. Its state is in ~/.network-namespace.

configure and get print the namespace as JSON on stdout. Errors go to stderr.

Exit status: exec exits with its command's status, or 128+N if signal N ended it. The other
commands exit 0, or 125 on an error.`,
	SilenceErrors: true,
	SilenceUsage:  true,
	Version:       version,
}

// exitError is the exit status of the command exec ran.
type exitError struct {
	code int
}

func (e *exitError) Error() string {
	return fmt.Sprintf("exit status %d", e.code)
}

// Execute runs the command line, and exits with a non-zero status if it fails: the status of the
// command exec ran, if that's why it failed, and otherwise 125.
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

// printJSON prints `v` as indented JSON.
func printJSON(w io.Writer, v any) error {
	encoder := json.NewEncoder(w)
	encoder.SetIndent("", "  ")

	return encoder.Encode(v)
}
