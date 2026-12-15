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
	Use:           "network-namespace",
	Short:         "Run commands in network namespaces of their own, with routes in and out",
	Long:          "Create network namespaces without root, so each gets a private localhost and several commands can listen on the same port, and control what reaches them and what they reach. Create one with configure and run commands in it with exec.",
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
