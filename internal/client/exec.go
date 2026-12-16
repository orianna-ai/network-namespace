//go:build linux

package client

import (
	"cmp"
	"context"
	"fmt"
	"net"
	"os"
	"os/signal"
	"syscall"

	"github.com/orianna-ai/network-namespace/internal/api"
	"github.com/orianna-ai/network-namespace/internal/paths"
	"github.com/orianna-ai/network-namespace/internal/seqpacket"
	"github.com/orianna-ai/network-namespace/internal/unixsocket"
)

// StartError is why a command exec was given didn't start.
type StartError struct {
	// Code is what exec exits with: 127 if the command wasn't found, 126 if it couldn't be run,
	// and 125 otherwise.
	Code int

	// Message says why the command didn't start.
	Message string
}

// Error says why the command didn't start.
func (e *StartError) Error() string { return e.Message }

// Exec runs `command` in the namespace on the caller's stdin, stdout and stderr, passes on the
// caller's signals, and returns its exit code. If the command doesn't start, the error is a
// [*StartError].
func (c *Client) Exec(ctx context.Context, command []string) (int, error) {
	socket := paths.ExecSocket(c.root, c.name)

	conn, err := unixsocket.Dial(ctx, "unixpacket", socket)
	if err != nil {
		return 0, notRunning(c.name, err)
	}
	defer conn.Close()

	if err := startCommand(conn, command); err != nil {
		return 0, err
	}

	stop := forwardSignals(conn)
	defer stop()

	for {
		var message api.ExecStatus
		if _, err := seqpacket.ReceiveUnix(conn, &message); err != nil {
			return 0, fmt.Errorf("lost %s before the command exited: %w", c.name, err)
		}

		if message.ExitCode != nil {
			return *message.ExitCode, nil
		}
	}
}

// startCommand asks the daemon over `conn` to start `command` on this process's stdin, stdout,
// stderr, working directory and environment, and waits until it has. If the command didn't start,
// the error is a [*StartError].
func startCommand(conn *net.UnixConn, command []string) error {
	dir, err := os.Getwd()
	if err != nil {
		return err
	}

	request := api.ExecRequest{Command: command, Env: os.Environ(), Dir: dir}
	if err := seqpacket.SendUnix(conn, request, os.Stdin, os.Stdout, os.Stderr); err != nil {
		return err
	}

	var started api.ExecStatus
	if _, err := seqpacket.ReceiveUnix(conn, &started); err != nil {
		return err
	}

	if started.Started {
		return nil
	}

	code := api.ExitFailure
	if started.ExitCode != nil {
		code = *started.ExitCode
	}

	return &StartError{Code: code, Message: cmp.Or(started.Error, "the command didn't start")}
}

// forwardSignals passes the signals exec passes on to the command over `conn` until the returned
// function is called.
func forwardSignals(conn *net.UnixConn) func() {
	signals := make(chan os.Signal, 8)

	signal.Notify(
		signals,
		syscall.SIGINT,
		syscall.SIGTERM,
		syscall.SIGHUP,
		syscall.SIGQUIT,
		syscall.SIGCONT,
		syscall.SIGWINCH,
	)

	go func() {
		for sig := range signals {
			_ = seqpacket.SendUnix(conn, api.ExecSignal{Signal: int(sig.(syscall.Signal))})
		}
	}()

	return func() {
		signal.Stop(signals)
		close(signals)
	}
}
