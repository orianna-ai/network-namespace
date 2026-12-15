package cmd

import (
	"encoding/json"
	"log"
	"os"
	"os/signal"
	"syscall"

	"github.com/spf13/cobra"

	"github.com/orianna-ai/network-namespace/internal/api"
	"github.com/orianna-ai/network-namespace/internal/control"
	"github.com/orianna-ai/network-namespace/internal/server"
)

// serveCommand is the hidden command create runs in the background to serve a namespace.
const serveCommand = "__serve"

var serveCmd = &cobra.Command{
	Use:    serveCommand + " NAME SPEC",
	Hidden: true,
	Args:   cobra.ExactArgs(2),
	RunE: func(cmd *cobra.Command, args []string) error {
		log.SetFlags(log.LstdFlags)
		log.SetPrefix("network-namespace: ")

		var spec api.Spec
		if err := json.Unmarshal([]byte(args[1]), &spec); err != nil {
			return err
		}

		srv, err := server.Start(args[0], spec)
		if err != nil {
			return err
		}
		defer srv.Close()

		closeAPI, err := control.Serve(args[0], backend{srv})
		if err != nil {
			return err
		}
		defer closeAPI()

		signals := make(chan os.Signal, 1)
		signal.Notify(signals, syscall.SIGTERM, syscall.SIGINT, syscall.SIGHUP)

		select {
		case <-signals:
		case <-srv.Done():
		}

		return nil
	},
}

func init() {
	rootCmd.AddCommand(serveCmd)
}
