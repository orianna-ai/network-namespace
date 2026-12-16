// Package server serves a running namespace's API on Unix sockets in its directory. Get, update and
// delete are HTTP on api.sock; exec passes the caller's stdin, stdout and stderr over the packet
// socket exec.sock.
package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"syscall"

	"github.com/orianna-ai/network-namespace/internal/api"
	"github.com/orianna-ai/network-namespace/internal/daemon"
	"github.com/orianna-ai/network-namespace/internal/netns"
	"github.com/orianna-ai/network-namespace/internal/seqpacket"
)

// maxBody is the largest request body the API reads.
const maxBody = 16 << 20

// Serve serves `d`'s API for the namespace `name` in `dir` until the returned function is called.
// configure holds the namespace's lock while the daemon starts, so nothing else serves it at once.
func Serve(dir, name string, d *daemon.Daemon) (func(), error) {
	if err := api.CheckSocketPaths(dir, name); err != nil {
		return nil, err
	}

	if err := os.MkdirAll(api.Dir(dir, name), 0o700); err != nil {
		return nil, err
	}

	path, execPath := api.SocketPath(dir, name), api.ExecSocketPath(dir, name)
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

	server := &http.Server{Handler: handler(d)}
	go func() { _ = server.Serve(listener) }()

	go serveExecs(execListener, d)

	return func() {
		removeIfSame(execPath, execSocket)
		removeIfSame(path, socket)

		server.Close()
		execListener.Close()
	}, nil
}

// removeStale removes the sockets at `path` and `execPath` that a namespace that stopped left
// behind, or reports that the namespace `name` is running.
func removeStale(name, path, execPath string) error {
	if conn, err := net.Dial("unix", path); err == nil {
		conn.Close()
		return fmt.Errorf("a namespace called %s is already running", name)
	}

	_ = os.Remove(path)
	_ = os.Remove(execPath)

	return nil
}

// listen listens on a new Unix socket at `path`, and returns the socket as it is on disk. The
// listener leaves the socket when it closes: Serve removes its sockets first, and only those it
// made, so that a namespace started under the same name once they're gone keeps its own. exec.sock
// goes before api.sock, as configure starts a new daemon only once api.sock is gone.
func listen(network, path string) (*net.UnixListener, os.FileInfo, error) {
	listener, err := net.ListenUnix(network, &net.UnixAddr{Name: path, Net: network})
	if err != nil {
		return nil, nil, err
	}

	listener.SetUnlinkOnClose(false)

	info, err := os.Stat(path)
	if err != nil {
		listener.Close()
		return nil, nil, err
	}

	return listener, info, nil
}

// removeIfSame removes the file at `path` if it's still `info`.
func removeIfSame(path string, info os.FileInfo) {
	if current, err := os.Stat(path); err == nil && os.SameFile(current, info) {
		_ = os.Remove(path)
	}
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

// handler serves the HTTP API. Every error is JSON: {"error": "..."}.
func handler(d *daemon.Daemon) http.Handler {
	mux := http.NewServeMux()

	mux.HandleFunc("/v1/namespace", func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			reply(w, d.Get())
		case http.MethodDelete:
			reply(w, struct{}{})

			go d.Close()
		default:
			methodNotAllowed(w, r, "GET, DELETE")
		}
	})

	mux.HandleFunc("/v1/namespace/spec", handleSpec(d))
	mux.HandleFunc("/v1/namespace/routes", handleRoutes(d))

	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		replyError(w, http.StatusNotFound, fmt.Errorf("no %s in the API", r.URL.Path))
	})

	return mux
}

// handleSpec changes the namespace's spec: PUT replaces its routes with the spec's, and PATCH adds
// the spec's routes to its own.
func handleSpec(d *daemon.Daemon) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPut && r.Method != http.MethodPatch {
			methodNotAllowed(w, r, "PUT, PATCH")
			return
		}

		var spec api.Spec
		if err := api.Decode(http.MaxBytesReader(w, r.Body, maxBody), &spec); err != nil {
			replyDecodeError(w, err)
			return
		}

		if err := d.Update(spec, r.Method == http.MethodPatch); err != nil {
			replyError(w, http.StatusUnprocessableEntity, err)
			return
		}

		reply(w, d.Get())
	}
}

// handleRoutes removes routes: DELETE removes the routes that match the route it's given, as
// [api.Route.Matches] has it, and answers 404 if none does.
func handleRoutes(d *daemon.Daemon) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodDelete {
			methodNotAllowed(w, r, "DELETE")
			return
		}

		var filter api.Route
		if err := api.Decode(http.MaxBytesReader(w, r.Body, maxBody), &filter); err != nil {
			replyDecodeError(w, err)
			return
		}

		if filter.Kind() == "" {
			replyError(w, http.StatusUnprocessableEntity, errors.New("give one kind of route"))
			return
		}

		err := d.RemoveRoutes(filter)
		if errors.Is(err, daemon.ErrNoRoute) {
			replyError(w, http.StatusNotFound, err)
			return
		}

		if err != nil {
			replyError(w, http.StatusUnprocessableEntity, err)
			return
		}

		reply(w, d.Get())
	}
}

// reply writes `v` as JSON.
func reply(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")

	data, err := json.Marshal(v)
	if err != nil {
		replyError(w, http.StatusInternalServerError, err)
		return
	}

	_, _ = w.Write(append(data, '\n'))
}

// replyError writes `err` as JSON, {"error": "..."}, with `status`.
func replyError(w http.ResponseWriter, status int, err error) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
}

// replyDecodeError says why the request's spec couldn't be read: 413 if it's too large, and 400
// otherwise.
func replyDecodeError(w http.ResponseWriter, err error) {
	var tooLarge *http.MaxBytesError

	switch {
	case errors.As(err, &tooLarge):
		replyError(
			w,
			http.StatusRequestEntityTooLarge,
			fmt.Errorf("the spec is over %d bytes", tooLarge.Limit),
		)
	case errors.Is(err, api.ErrEmpty):
		replyError(w, http.StatusBadRequest, errors.New("the request has no spec"))
	default:
		replyError(w, http.StatusBadRequest, fmt.Errorf("the spec: %w", err))
	}
}

// methodNotAllowed says `r`'s method isn't one of `allowed`.
func methodNotAllowed(w http.ResponseWriter, r *http.Request, allowed string) {
	w.Header().Set("Allow", allowed)
	replyError(
		w,
		http.StatusMethodNotAllowed,
		fmt.Errorf("%s %s isn't allowed: use %s", r.Method, r.URL.Path, allowed),
	)
}

// serveExec runs the command one exec asks for, on the stdin, stdout and stderr it passes, and
// sends back whether it started and how it exited.
func serveExec(conn *net.UnixConn, d *daemon.Daemon) {
	defer conn.Close()

	var request api.ExecRequest

	files, err := seqpacket.ReceiveUnix(conn, &request)
	if err != nil {
		return
	}

	if len(files) != 3 {
		seqpacket.Close(files)

		_ = seqpacket.SendUnix(conn, api.ExecStatus{Error: "exec needs stdin, stdout and stderr"})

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
		return 127
	case errors.Is(err, syscall.EACCES), errors.Is(err, syscall.ENOEXEC),
		errors.Is(err, syscall.EISDIR):
		return 126
	default:
		return 125
	}
}
