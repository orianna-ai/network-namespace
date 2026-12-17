//go:build linux

package cmd

import (
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"github.com/spf13/cobra"

	"github.com/orianna-ai/network-namespace/internal/api"
	"github.com/orianna-ai/network-namespace/internal/client"
	"github.com/orianna-ai/network-namespace/internal/daemon"
	"github.com/orianna-ai/network-namespace/internal/server"
)

// daemonCmd is the daemon command. However it ends, the namespace has ended, with its Docker
// objects removed, before its API sockets go, as create starts a namespace of the same name once
// they're gone, and the namespace's own clean-up mustn't touch the new one's.
var daemonCmd = &cobra.Command{
	Use:    client.DaemonCommand + " NAME",
	Hidden: true,
	Args:   cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		slog.SetDefault(slog.New(slog.NewTextHandler(os.Stderr, nil)))

		status := statusPipe()

		d, closeAPI, err := startDaemon(args[0])
		if err != nil {
			_, _ = fmt.Fprint(status, err)
			return err
		}
		defer closeAPI()
		defer d.Close()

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

// statusPipe is the daemon's end of the status pipe. Nothing the daemon starts inherits it, or
// create wouldn't see it close.
func statusPipe() *os.File {
	syscall.CloseOnExec(client.StatusFD)
	return os.NewFile(client.StatusFD, "status")
}

// startDaemon starts the namespace `name` as the spec on stdin describes, and serves its API. The
// spec comes on stdin, as it can be too long for an argument.
func startDaemon(name string) (*daemon.Daemon, func(), error) {
	var spec api.NamespaceSpec
	if err := api.Decode(os.Stdin, &spec); err != nil {
		return nil, nil, fmt.Errorf("read the spec: %w", err)
	}

	d, err := daemon.Start(rootDir, name, spec)
	if err != nil {
		return nil, nil, err
	}

	closeAPI, err := server.Serve(rootDir, name, d)
	if err != nil {
		d.Close()
		return nil, nil, err
	}

	return d, closeAPI, nil
}
