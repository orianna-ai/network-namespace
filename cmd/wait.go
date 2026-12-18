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

// errWaitTimedOut is the cause of a wait's context ending at its timeout.
var errWaitTimedOut = errors.New("timed out")

var (
	// waitTCPPorts is wait's --listening-tcp-port: the TCP ports to wait for.
	waitTCPPorts []string

	// waitTimeout is wait's --timeout.
	waitTimeout time.Duration
)

// waitCmd is the wait command.
var waitCmd = &cobra.Command{
	Use:   "wait NAME CONDITION... [--timeout DURATION]",
	Short: "Wait until conditions hold inside a network namespace",
	Long: `Wait until every condition given holds in the running namespace NAME, then exit 0. Each
condition is a flag, and all of them must hold at once (AND). At least one is required, and a
condition flag can be given more than once. More kinds of condition may be added later.

Conditions:
  --listening-tcp-port PORT
      Holds while a TCP socket listens on PORT inside the namespace, on any address, as get's
      status.listening_ports shows: a command's, or a port a container of the namespace
      publishes. A UDP socket on PORT doesn't count, nor does a to-docker route's Docker API.
      A from-host route for every port forwards PORT by the time wait sees it, so get shows its
      host port in status.routes as soon as wait returns.

wait asks the namespace every 100ms, and prints nothing on success. --timeout is a duration such
as 30s, 2m or 1m30s, and must be positive; it's 60s by default, long enough for a dev server to
boot, short enough that a broken one fails a script rather than hang it.

Exit status:
  0    every condition holds
  1    --timeout passed first; stderr names the conditions that didn't hold
  125  NAME isn't running, or ended while wait waited, or the flags are wrong

wait replaces a loop of get, jq and sleep, as after starting a server in the background with exec.`,
	DisableFlagsInUseLine: true,
	Example: `  network-namespace exec web -- npm run dev &
  network-namespace wait web --listening-tcp-port 3000
  network-namespace wait web --listening-tcp-port 3000 --listening-tcp-port 5432 --timeout 2m`,
	Args: cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		if err := api.ValidateName(args[0]); err != nil {
			return err
		}

		ports, err := parseWaitFlags()
		if err != nil {
			return err
		}

		return waitFor(cmd.Context(), args[0], ports, waitTimeout)
	},
}

func init() {
	rootCmd.AddCommand(waitCmd)

	flags := waitCmd.Flags()
	flags.StringArrayVar(&waitTCPPorts, "listening-tcp-port", nil,
		"hold while a TCP socket listens on `PORT` inside, on any address; from 1 to 65535")
	flags.DurationVar(&waitTimeout, "timeout", defaultWaitTimeout,
		"how long to wait, as a `DURATION` such as 30s or 2m")
}

// waitFor waits until each of `ports` listens over TCP inside the namespace `name`, and exits
// ExitTimeout if `timeout` passes first.
func waitFor(ctx context.Context, name string, ports []uint16, timeout time.Duration) error {
	ctx, cancel := context.WithTimeoutCause(ctx, timeout,
		fmt.Errorf("%w after %s", errWaitTimedOut, timeout))
	defer cancel()

	err := client.New(rootDir, name).WaitListening(ctx, ports)
	if errors.Is(err, errWaitTimedOut) {
		return &exitError{code: api.ExitTimeout, err: err}
	}

	return err
}

// parseWaitFlags checks wait's flags, and returns the ports --listening-tcp-port gives, each once.
func parseWaitFlags() ([]uint16, error) {
	if len(waitTCPPorts) == 0 {
		return nil, errors.New("give a condition to wait for, as --listening-tcp-port PORT")
	}

	if waitTimeout <= 0 {
		return nil, fmt.Errorf("--timeout %s isn't positive", waitTimeout)
	}

	var ports []uint16

	for _, value := range waitTCPPorts {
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

// parsePort is the port --listening-tcp-port `value` gives, from 1 to 65535.
func parsePort(value string) (uint16, error) {
	port, err := strconv.ParseUint(value, 10, 16)
	if err != nil || port == 0 {
		return 0, fmt.Errorf("--listening-tcp-port %q isn't a port from 1 to 65535", value)
	}

	return uint16(port), nil
}
