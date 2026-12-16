package client

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/orianna-ai/network-namespace/internal/api"
	"github.com/orianna-ai/network-namespace/internal/paths"
	"github.com/orianna-ai/network-namespace/internal/seqpacket"
	"github.com/orianna-ai/network-namespace/internal/unixsocket"
)

// Exec runs `command` in the namespace on the caller's stdin, stdout and stderr, passes on the
// caller's signals, and returns its exit code. If the command doesn't start, the error is a
// [*StartError].
func (c *Client) Exec(command []string) (int, error) {
	socket := paths.ExecSocket(c.root, c.name)

	conn, err := unixsocket.Dial(context.Background(), "unixpacket", socket)
	if err != nil {
		return 0, notRunning(c.name, err)
	}
	defer conn.Close()

	dir, err := os.Getwd()
	if err != nil {
		return 0, err
	}

	request := api.ExecRequest{Command: command, Env: os.Environ(), Dir: dir}
	if err := seqpacket.SendUnix(conn, request, os.Stdin, os.Stdout, os.Stderr); err != nil {
		return 0, err
	}

	var started api.ExecStatus
	if _, err := seqpacket.ReceiveUnix(conn, &started); err != nil {
		return 0, err
	}

	if started.Error != "" {
		code := 125
		if started.ExitCode != nil {
			code = *started.ExitCode
		}

		return 0, &StartError{Code: code, Message: started.Error}
	}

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
	defer signal.Stop(signals)

	go func() {
		for sig := range signals {
			_ = seqpacket.SendUnix(conn, api.ExecSignal{Signal: int(sig.(syscall.Signal))})
		}
	}()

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
