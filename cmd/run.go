package cmd

import (
	"log"
	"os"
	"os/signal"
	"strconv"
	"syscall"

	"github.com/spf13/cobra"

	"github.com/orianna-ai/network-namespace/internal/api"
	"github.com/orianna-ai/network-namespace/internal/daemon"
	"github.com/orianna-ai/network-namespace/internal/server"
)

var (
	runName  string
	runFlags specFlags
)

var runCmd = &cobra.Command{
	Use:   "run [--name NAME] [-f FILE] [--inbound ROUTE]... [--outbound ROUTE]... -- COMMAND [ARG...]",
	Short: "Run a command in a network namespace of its own",
	Long:  "Create a network namespace, run a command in it, and delete it when the command exits, with its exit status. The namespace takes the same flags as configure, and while it runs, get, configure and exec reach it under --name.",
	Example: `  # two dev servers on port 3000, on host ports 32001 and 32002
  network-namespace run --inbound 32001:3000 --outbound internet -- npm run dev
  network-namespace run --inbound 32002:3000 --outbound internet -- npm run dev`,
	Args: cobra.MinimumNArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		log.SetFlags(0)
		log.SetPrefix("network-namespace: ")

		name := runName
		if name == "" {
			name = "run-" + strconv.Itoa(os.Getpid())
		}

		if err := api.ValidateName(name); err != nil {
			return err
		}

		spec, err := runFlags.spec(name)
		if err != nil {
			return err
		}

		dir, err := os.Getwd()
		if err != nil {
			return err
		}

		d, err := daemon.Start(name, spec)
		if err != nil {
			return err
		}
		defer d.Close()

		closeAPI, err := server.Serve(namespacesDir, name, d)
		if err != nil {
			return err
		}
		defer closeAPI()

		process, err := d.Exec(args, os.Environ(), dir, [3]*os.File{os.Stdin, os.Stdout, os.Stderr})
		if err != nil {
			return err
		}

		signals := make(chan os.Signal, 8)
		signal.Notify(signals, syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP, syscall.SIGQUIT)
		defer signal.Stop(signals)

		go func() {
			for sig := range signals {
				_ = process.Signal(sig.(syscall.Signal))
			}
		}()

		return &exitError{code: process.Wait()}
	},
}

func init() {
	rootCmd.AddCommand(runCmd)

	runCmd.Flags().SetInterspersed(false)
	runCmd.Flags().StringVar(&runName, "name", "", "name for get, configure and exec to reach the namespace by (default: run-<pid>)")
	runFlags.register(runCmd.Flags())
}
