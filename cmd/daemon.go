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
// which reads its spec as JSON on stdin.
const daemonCommand = "__daemon"

var daemonCmd = &cobra.Command{
	Use:    daemonCommand + " NAME",
	Hidden: true,
	Args:   cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		slog.SetDefault(slog.New(slog.NewTextHandler(os.Stderr, nil)))

		// The spec comes on stdin, as it can be too long for an argument.
		var spec api.Spec
		if err := api.Decode(os.Stdin, &spec); err != nil {
			return fmt.Errorf("read the spec: %w", err)
		}

		d, err := daemon.Start(namespacesDir, args[0], spec)
		if err != nil {
			return err
		}
		defer d.Close()

		closeAPI, err := server.Serve(namespacesDir, args[0], d)
		if err != nil {
			return err
		}
		defer closeAPI()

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
