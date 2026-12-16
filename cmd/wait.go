//go:build linux

package cmd

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"time"

	"github.com/spf13/cobra"

	"github.com/orianna-ai/network-namespace/internal/api"
	"github.com/orianna-ai/network-namespace/internal/client"
)

// defaultWaitTimeout is how long wait waits without --timeout.
const defaultWaitTimeout = 60 * time.Second

var (
	// waitPorts is wait's --port: the ports to wait for.
	waitPorts []string

	// waitTimeout is wait's --timeout.
	waitTimeout time.Duration
)

// waitCmd is the wait command.
var waitCmd = &cobra.Command{
	Use:   "wait NAME --port PORT [--port PORT]... [--timeout DURATION]",
	Short: "Wait until TCP ports listen inside a network namespace",
	Long: `Wait until something inside the running namespace NAME listens on every --port, then
exit 0. A port counts once get shows it in status.listening_ports: a TCP socket a command inside
listens on, or a port a container of the namespace publishes. UDP sockets don't count, and
neither does the port of a to-docker route's Docker API. wait prints nothing on success.

wait asks the namespace every 100ms. It exits 125 if --timeout passes first, naming the ports not
listening yet, and at once if NAME isn't running or ends while it waits. --timeout is a duration
such as 30s, 2m or 1m30s, and must be positive. A port given twice is waited for once.

wait replaces a loop of get, jq and sleep, as after starting a server in the background with exec.`,
	DisableFlagsInUseLine: true,
	Example: `  network-namespace exec web -- npm run dev &
  network-namespace wait web --port 3000
  network-namespace wait web --port 3000 --port 5432 --timeout 2m`,
	Args: cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		if err := api.ValidateName(args[0]); err != nil {
			return err
		}

		ports, err := parseWaitFlags()
		if err != nil {
			return err
		}

		ctx, cancel := context.WithTimeoutCause(cmd.Context(), waitTimeout,
			fmt.Errorf("timed out after %s", waitTimeout))
		defer cancel()

		return client.New(rootDir, args[0]).WaitListening(ctx, ports)
	},
}

func init() {
	rootCmd.AddCommand(waitCmd)

	flags := waitCmd.Flags()
	flags.StringArrayVar(&waitPorts, "port", nil,
		"wait for the TCP `PORT` to listen inside, from 1 to 65535; give it once for each port")
	flags.DurationVar(&waitTimeout, "timeout", defaultWaitTimeout,
		"how long to wait, as a `DURATION` such as 30s or 2m")
}

// parseWaitFlags checks wait's flags, and returns the ports --port gives, each once.
func parseWaitFlags() ([]uint16, error) {
	if len(waitPorts) == 0 {
		return nil, errors.New("give a port to wait for, as --port PORT")
	}

	if waitTimeout <= 0 {
		return nil, fmt.Errorf("--timeout %s isn't positive", waitTimeout)
	}

	var ports []uint16

	for _, value := range waitPorts {
		port, err := parsePort(value)
		if err != nil {
			return nil, err
		}

		if !slices.Contains(ports, port) {
			ports = append(ports, port)
		}
	}

	return ports, nil
}

// parsePort is the port --port `value` gives, from 1 to 65535.
func parsePort(value string) (uint16, error) {
	port, err := strconv.ParseUint(value, 10, 16)
	if err != nil || port == 0 {
		return 0, fmt.Errorf("--port %q isn't a port from 1 to 65535", value)
	}

	return uint16(port), nil
}
