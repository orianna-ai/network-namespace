package cmd

import (
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"github.com/spf13/cobra"

	"github.com/orianna-ai/network-namespace/internal/api"
	"github.com/orianna-ai/network-namespace/internal/daemon"
	"github.com/orianna-ai/network-namespace/internal/server"
)

// daemonCommand is the hidden command configure runs in the background: the namespace's daemon,
// which reads its spec as JSON on stdin and says on its status pipe whether it started.
const daemonCommand = "__daemon"

var daemonCmd = &cobra.Command{
	Use:    daemonCommand + " NAME",
	Hidden: true,
	Args:   cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		slog.SetDefault(slog.New(slog.NewTextHandler(os.Stderr, nil)))

		// configure reads why the daemon failed to start from the status pipe. Nothing else
		// may inherit it, or configure wouldn't see it close.
		syscall.CloseOnExec(statusFD)
		status := os.NewFile(statusFD, "status")

		closeAPI, d, err := startDaemon(args[0])
		if err != nil {
			_, _ = fmt.Fprint(status, err)
			return err
		}
		defer d.Close()
		defer closeAPI()

		status.Close()

		signals := make(chan os.Signal, 1)
		signal.Notify(signals, syscall.SIGTERM, syscall.SIGINT, syscall.SIGHUP)

		select {
		case <-signals:
		case <-d.Done():
		}

		return nil
	},
}

func init() {
	rootCmd.AddCommand(daemonCmd)
}

// statusFD is the daemon's end of the status pipe: configure passes it as the first extra file.
// The daemon writes why it failed to start, or closes it once it serves its API.
const statusFD = 3

// startDaemon starts the namespace `name` as the spec on stdin describes, and serves its API.
func startDaemon(name string) (func(), *daemon.Daemon, error) {
	// The spec comes on stdin, as it can be too long for an argument.
	var spec api.Spec
	if err := api.Decode(os.Stdin, &spec); err != nil {
		return nil, nil, fmt.Errorf("read the spec: %w", err)
	}

	d, err := daemon.Start(namespacesDir, name, spec)
	if err != nil {
		return nil, nil, err
	}

	closeAPI, err := server.Serve(namespacesDir, name, d)
	if err != nil {
		d.Close()
		return nil, nil, err
	}

	return closeAPI, d, nil
}
