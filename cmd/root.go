//go:build linux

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

	"github.com/orianna-ai/network-namespace/internal/api"
	"github.com/orianna-ai/network-namespace/internal/paths"
)

// rootDir is ~/.network-namespace, which holds each namespace's folder and the IP locks. setRootDir
// sets it before any command runs.
var rootDir paths.RootDir

// setRootDir sets rootDir from the user's home folder.
func setRootDir(*cobra.Command, []string) error {
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}

	rootDir = paths.RootDir(filepath.Join(home, ".network-namespace"))

	return nil
}

// rootCmd is the network-namespace command, which the others are under.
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
  network-namespace exec web -- npm run dev &           # run a command inside, in the background
  network-namespace wait web --listening-tcp-port 3000  # wait until it listens on 3000
  network-namespace get web                             # see its routes and host ports
  network-namespace delete web                          # stop everything in it

A namespace runs in the background until it's deleted, and doesn't survive a reboot. Its
sockets, log and lock are in ~/.network-namespace/namespace/NAME.

How it works: create starts a daemon, which starts a helper in new user, network, IPC and UTS
namespaces, mapping only the caller's uid, so no privileges are needed. The helper brings up
loopback and a TAP device, and starts commands without capabilities, as their subreaper. A
userspace TCP/IP stack in the daemon serves the TAP device, checks each connection against the
routes and carries it on over an ordinary socket. Only the network is private: commands see the
host's files and processes as the same user.

A NAME is up to 63 letters, digits, '.', '_' and '-', starting with a letter or digit.

get and list print JSON on stdout, and port prints addresses. create, route, wait and delete
print nothing on success: run get or port to see what they did. exec's stdout and stderr are its
command's. Errors go to stderr, each line starting with "network-namespace: ".

Exit status: exec exits with its command's status, or 128+N if signal N ended it. If the command
doesn't start, exec exits 127 if it wasn't found and 126 if it couldn't be run. If exec itself
fails, as when the namespace isn't running, it exits 125. wait and port exit 1 if their timeout
passes. The other commands exit 0, or 125 on an error.`,
	SilenceErrors:     true,
	SilenceUsage:      true,
	Version:           api.Version(),
	PersistentPreRunE: setRootDir,
}

// exitError is the status exec exits with.
type exitError struct {
	// code is the exit status.
	code int

	// err is why the command didn't start, if it didn't.
	err error
}

// Error is the exit status, as an error message.
func (e *exitError) Error() string {
	return fmt.Sprintf("exit status %d", e.code)
}

// Execute runs the command line, and exits with a non-zero status if it fails: the status exec
// gives, if that's why it failed, and otherwise 125.
func Execute() {
	err := rootCmd.Execute()
	if err == nil {
		return
	}

	if exit, ok := errors.AsType[*exitError](err); ok {
		if exit.err != nil {
			printError(exit.err)
		}

		os.Exit(exit.code)
	}

	printError(err)
	os.Exit(api.ExitFailure)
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
