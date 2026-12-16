//go:build linux

package client

import (
	"cmp"
	"net"
	"os"
	"os/signal"
	"syscall"

	"github.com/orianna-ai/network-namespace/internal/api"
	"github.com/orianna-ai/network-namespace/internal/seqpacket"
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
