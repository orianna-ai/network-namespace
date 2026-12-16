package cmd

import (
	"encoding/json"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"github.com/spf13/cobra"

	"github.com/orianna-ai/network-namespace/internal/api"
	"github.com/orianna-ai/network-namespace/internal/daemon"
	"github.com/orianna-ai/network-namespace/internal/server"
)

// daemonCommand is the hidden command configure runs in the background: the namespace's daemon.
const daemonCommand = "__daemon"

var daemonCmd = &cobra.Command{
	Use:    daemonCommand + " NAME SPEC",
	Hidden: true,
	Args:   cobra.ExactArgs(2),
	RunE: func(cmd *cobra.Command, args []string) error {
		slog.SetDefault(slog.New(slog.NewTextHandler(os.Stderr, nil)))

		var spec api.Spec
		if err := json.Unmarshal([]byte(args[1]), &spec); err != nil {
			return err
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
