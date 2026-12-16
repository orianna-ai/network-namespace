// Package server serves a running namespace's API on Unix sockets. Get, update and delete are
// HTTP on <name>.sock; exec passes the caller's stdin, stdout and stderr over the packet socket
// <name>.exec.sock.
package server

import (
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"syscall"

	"golang.org/x/sys/unix"

	"github.com/orianna-ai/network-namespace/internal/api"
	"github.com/orianna-ai/network-namespace/internal/daemon"
	"github.com/orianna-ai/network-namespace/internal/seqpacket"
)

// Serve serves `d`'s API for the namespace `name` in `dir` until the returned function is called.
func Serve(dir, name string, d *daemon.Daemon) (func(), error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}

	path := api.SocketPath(dir, name)
	if len(api.ExecSocketPath(dir, name)) >= len(unix.RawSockaddrUnix{}.Path) {
		return nil, fmt.Errorf(
			"%s is too long for a socket path: use a shorter name",
			api.ExecSocketPath(dir, name),
		)
	}

	if conn, err := net.Dial("unix", path); err == nil {
		conn.Close()
		return nil, fmt.Errorf("a namespace called %s is already running", name)
	}

	_ = os.Remove(path)
	_ = os.Remove(api.ExecSocketPath(dir, name))

	execListener, err := net.ListenUnix(
		"unixpacket",
		&net.UnixAddr{Name: api.ExecSocketPath(dir, name), Net: "unixpacket"},
	)
	if err != nil {
		return nil, err
	}

	listener, err := net.Listen("unix", path)
	if err != nil {
		execListener.Close()
		return nil, err
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/namespace", func(w http.ResponseWriter, r *http.Request) {
		reply(w, d.Get(), nil)
	})
	mux.HandleFunc("PUT /v1/namespace/spec", func(w http.ResponseWriter, r *http.Request) {
		var spec api.Spec
		if err := json.NewDecoder(r.Body).Decode(&spec); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}

		if err := d.Update(spec); err != nil {
			reply(w, nil, err)
			return
		}

		reply(w, d.Get(), nil)
	})
	mux.HandleFunc("DELETE /v1/namespace", func(w http.ResponseWriter, r *http.Request) {
		reply(w, struct{}{}, nil)

		go d.Close()
	})

	server := &http.Server{Handler: mux}
	go func() { _ = server.Serve(listener) }()

	go func() {
		for {
			conn, err := execListener.AcceptUnix()
			if err != nil {
				return
			}

			go serveExec(conn, d)
		}
	}()

	return func() {
		server.Close()
		execListener.Close()

		_ = os.Remove(path)
		_ = os.Remove(api.ExecSocketPath(dir, name))
	}, nil
}

func reply(w http.ResponseWriter, v any, err error) {
	w.Header().Set("Content-Type", "application/json")

	if err != nil {
		w.WriteHeader(http.StatusUnprocessableEntity)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})

		return
	}

	_ = json.NewEncoder(w).Encode(v)
}

func serveExec(conn *net.UnixConn, d *daemon.Daemon) {
	defer conn.Close()

	var request api.ExecRequest

	files, err := seqpacket.ReceiveUnix(conn, &request)
	if err != nil {
		return
	}

	if len(files) != 3 {
		seqpacket.Close(files)

		_ = seqpacket.SendUnix(conn, api.ExecMessage{Error: "exec needs stdin, stdout and stderr"})

		return
	}

	process, err := d.Exec(
		request.Command,
		request.Env,
		request.Dir,
		[3]*os.File{files[0], files[1], files[2]},
	)
	seqpacket.Close(files)

	if err != nil {
		_ = seqpacket.SendUnix(conn, api.ExecMessage{Error: err.Error()})
		return
	}

	if err := seqpacket.SendUnix(conn, api.ExecMessage{Started: true}); err != nil {
		_ = process.Signal(syscall.SIGHUP)
	}

	// Pass on the client's signals, and hang up on the command if the client goes away.
	exited := make(chan struct{})

	go func() {
		for {
			var message api.ExecMessage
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
	}()

	code := process.Wait()

	close(exited)

	_ = seqpacket.SendUnix(conn, api.ExecMessage{ExitCode: &code})
}
