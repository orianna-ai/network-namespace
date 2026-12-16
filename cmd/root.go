// Package cmd is network-namespace's command line.
package cmd

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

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

Create a namespace with configure, give it routes with route, and run commands in it with
exec. A namespace runs in the
background until it's deleted, and doesn't survive a reboot. Each namespace's sockets, log and lock
are in a directory of ~/.network-namespace named for a hash of its name.

A NAME can be any string that isn't empty and has no control characters. Put -- before a NAME
that starts with -, as in get -- -x.

configure, route and get print the namespace as JSON on stdout. Errors go to stderr.

Exit status: exec exits with its command's status, or 128+N if signal N ended it. If the command
doesn't start, exec exits 127 if it wasn't found and 126 if it couldn't be run. If exec itself
fails, as when the namespace isn't running, it exits 125. The other commands exit 0, or 125 on an
error.`,
	SilenceErrors: true,
	SilenceUsage:  true,
	Version:       version,
}

// exitError is the status exec exits with.
type exitError struct {
	// code is the exit status.
	code int

	// err is why the command didn't start, if it didn't.
	err error
}

func (e *exitError) Error() string {
	return fmt.Sprintf("exit status %d", e.code)
}

// Execute runs the command line, and exits with a non-zero status if it fails: the status exec
// gives, if that's why it failed, and otherwise 125.
func Execute() {
	err := rootCmd.Execute()

	var exit *exitError
	if errors.As(err, &exit) {
		if exit.err != nil {
			printError(exit.err)
		}

		os.Exit(exit.code)
	} else if err != nil {
		printError(err)
		os.Exit(125)
	}
}

// printError prints `err` on stderr, each line after "network-namespace: ".
func printError(err error) {
	for line := range strings.Lines(err.Error()) {
		fmt.Fprint(os.Stderr, "network-namespace: ", line)
	}

	if !strings.HasSuffix(err.Error(), "\n") {
		fmt.Fprintln(os.Stderr)
	}
}

// printJSON prints `v` as indented JSON.
func printJSON(w io.Writer, v any) error {
	encoder := json.NewEncoder(w)
	encoder.SetIndent("", "  ")

	return encoder.Encode(v)
}
