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

	"github.com/orianna-ai/network-namespace/internal/paths"
)

// namespacesDir is where namespaces serve their APIs and write their logs.
var namespacesDir = func() string {
	home, err := os.UserHomeDir()
	cobra.CheckErr(err)

	return filepath.Join(home, ".network-namespace")
}()

var version = "dev"

// maxSocketPath is the longest path a Unix socket can have on Linux, without its trailing NUL.
const maxSocketPath = 107

// checkSocketLengths reports whether namespaces' sockets in namespacesDir would be too long for
// Unix sockets, which fail with "invalid argument" when they are. Every name hashes to a folder
// of the same length, so one name's sockets stand for every name's.
func checkSocketLengths() error {
	dir := paths.Dir(namespacesDir, "")
	for _, path := range []string{paths.APISocket(dir), paths.ExecSocket(dir)} {
		if len(path) > maxSocketPath {
			return fmt.Errorf(
				"%s is %d bytes, and a Unix socket's path can be at most %d: use a shorter HOME",
				path,
				len(path),
				maxSocketPath,
			)
		}
	}

	return nil
}

var rootCmd = &cobra.Command{
	Use:   "network-namespace",
	Short: "Run commands in network namespaces of their own, with routes in and out",
	Long: `Give commands a private network with its own localhost, without root. Commands in
different namespaces can listen on the same port without clashing. Routes decide what reaches
them and what they reach: a namespace with no routes can't reach anything, and nothing can reach
it.

A typical session:

  network-namespace create web                          # start an empty namespace
  network-namespace route web to-internet               # let it reach the internet
  network-namespace route web from-host --internal-port 3000
                                                        # reach its port 3000 from the host
  network-namespace exec web -- npm run dev             # run a command inside
  network-namespace get web                             # see its routes and host ports
  network-namespace delete web                          # stop everything in it

A namespace runs in the background until it's deleted, and doesn't survive a reboot. Its
sockets, log and lock are in a directory of ~/.network-namespace named for a hash of its name.

A NAME can be any string that isn't empty and has no control characters. Put -- before a NAME
that starts with -, as in get -- -x.

create, route and get print the namespace as JSON on stdout. Errors go to stderr, each line
starting with "network-namespace: ".

Exit status: exec exits with its command's status, or 128+N if signal N ended it. If the command
doesn't start, exec exits 127 if it wasn't found and 126 if it couldn't be run. If exec itself
fails, as when the namespace isn't running, it exits 125. The other commands exit 0, or 125 on an
error.`,
	SilenceErrors: true,
	SilenceUsage:  true,
	PersistentPreRunE: func(*cobra.Command, []string) error {
		return checkSocketLengths()
	},
	Version: version,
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
