//go:build linux

// Package server serves a running namespace's API on Unix sockets in its directory. Get, replace
// (PUT), adding routes (PATCH), removing routes (DELETE /v1/namespace/routes) and delete are HTTP
// on api.sock; exec passes the caller's stdin, stdout and stderr over the packet socket exec.sock.
package server

import (
	"errors"
	"net"
	"net/http"
	"os"
	"syscall"
	"time"

	"github.com/orianna-ai/network-namespace/internal/api"
	"github.com/orianna-ai/network-namespace/internal/daemon"
	"github.com/orianna-ai/network-namespace/internal/netns"
	"github.com/orianna-ai/network-namespace/internal/paths"
	"github.com/orianna-ai/network-namespace/internal/seqpacket"
)

// Serve serves `d`'s API for the namespace `name` in `root` until the returned function is called.
// create and replace hold the namespace's lock while the daemon starts, so nothing else serves it
// at once. The returned function removes the sockets first, and only those Serve made, so that a
// namespace started under the same name once they're gone keeps its own; exec.sock goes before
// api.sock, as create starts a new daemon only once api.sock is gone.
func Serve(root, name string, d *daemon.Daemon) (func(), error) {
	if err := os.MkdirAll(paths.NamespaceDir(root, name), 0o700); err != nil {
		return nil, err
	}

	path, execPath := paths.APISocket(root, name), paths.ExecSocket(root, name)
	if err := removeStale(name, path, execPath); err != nil {
		return nil, err
	}

	execListener, execSocket, err := listen("unixpacket", execPath)
	if err != nil {
		return nil, err
	}

	listener, socket, err := listen("unix", path)
	if err != nil {
		execListener.Close()
		return nil, err
	}

	server := &http.Server{Handler: handler(d), ReadHeaderTimeout: requestTimeout}
	go func() { _ = server.Serve(listener) }()

	go serveExecs(execListener, d)

	return func() {
		removeIfSame(execPath, execSocket)
		removeIfSame(path, socket)

		server.Close()
		execListener.Close()
	}, nil
}

// serveExecs serves each exec that connects to `listener`, until it closes.
func serveExecs(listener *net.UnixListener, d *daemon.Daemon) {
	for {
		conn, err := listener.AcceptUnix()
		if err != nil {
			return
		}

		go serveExec(conn, d)
	}
}

// serveExec runs the command one exec asks for, on the stdin, stdout and stderr it passes, and
// sends back whether it started and how it exited.
func serveExec(conn *net.UnixConn, d *daemon.Daemon) {
	defer conn.Close()

	var request api.ExecRequest

	files, err := receiveExecRequest(conn, &request)
	if err != nil {
		return
	}

	if len(files) != 3 {
		seqpacket.CloseFiles(files)

		_ = seqpacket.SendUnix(conn, api.ExecStatus{Error: "exec needs stdin, stdout and stderr"})

		return
	}

	process, err := d.Exec(
		request.Command,
		request.Env,
		request.Dir,
		[3]*os.File{files[0], files[1], files[2]},
	)
	seqpacket.CloseFiles(files)

	if err != nil {
		code := startFailure(err)
		_ = seqpacket.SendUnix(conn, api.ExecStatus{Error: err.Error(), ExitCode: &code})

		return
	}

	if err := seqpacket.SendUnix(conn, api.ExecStatus{Started: true}); err != nil {
		_ = process.Signal(syscall.SIGHUP)
	}

	exited := make(chan struct{})
	go forwardSignals(conn, process, exited)

	code := process.Wait()

	close(exited)

	_ = seqpacket.SendUnix(conn, api.ExecStatus{ExitCode: &code})
}

// receiveExecRequest reads an exec's request into `request`, and returns the files passed with
// it. The request must come within requestTimeout.
func receiveExecRequest(conn *net.UnixConn, request *api.ExecRequest) ([]*os.File, error) {
	if err := conn.SetReadDeadline(time.Now().Add(requestTimeout)); err != nil {
		return nil, err
	}

	files, err := seqpacket.ReceiveUnix(conn, request)
	if err != nil {
		return nil, err
	}

	if err := conn.SetReadDeadline(time.Time{}); err != nil {
		seqpacket.CloseFiles(files)
		return nil, err
	}

	return files, nil
}

// forwardSignals passes the client's signals on to `process`, and hangs up on it if the client goes
// away before `exited` closes.
func forwardSignals(conn *net.UnixConn, process *netns.Process, exited <-chan struct{}) {
	for {
		var message api.ExecSignal
		if _, err := seqpacket.ReceiveUnix(conn, &message); err != nil {
			select {
			case <-exited:
			default:
				_ = process.Signal(syscall.SIGHUP)
			}

			return
		}

		if message.Signal != 0 {
			_ = process.Signal(syscall.Signal(message.Signal))
		}
	}
}

// startFailure is the exit code for a command that didn't start, as env and docker run use: 127
// if it wasn't found, 126 if it couldn't be run, and 125 otherwise.
func startFailure(err error) int {
	switch {
	case errors.Is(err, syscall.ENOENT):
		return api.ExitNotFound
	case errors.Is(err, syscall.EACCES), errors.Is(err, syscall.ENOEXEC),
		errors.Is(err, syscall.EISDIR):
		return api.ExitCannotRun
	default:
		return api.ExitFailure
	}
}
