//go:build linux

// Package server serves a running namespace's API on Unix sockets in its directory. Get, adding
// routes (PATCH), removing routes (DELETE /v1/namespace/routes) and delete are HTTP on api.sock;
// exec passes the caller's stdin, stdout and stderr over the packet socket exec.sock.
package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path"
	"syscall"
	"time"

	"github.com/orianna-ai/network-namespace/internal/api"
	"github.com/orianna-ai/network-namespace/internal/daemon"
	"github.com/orianna-ai/network-namespace/internal/netns"
	"github.com/orianna-ai/network-namespace/internal/paths"
	"github.com/orianna-ai/network-namespace/internal/seqpacket"
	"github.com/orianna-ai/network-namespace/internal/unixsocket"
)

// maxBody is the largest request body the API reads.
const maxBody = 16 << 20

// requestTimeout is how long a caller has to send its request once it connects: an HTTP request's
// header, or an exec's request. It also bounds how long an HTTP connection may sit idle between
// requests. One that sends nothing doesn't hold its connection forever.
var requestTimeout = 10 * time.Second

// Serve serves `d`'s API for the namespace `name` in `root` until the returned function is called.
// create holds the namespace's lock while the daemon starts, so nothing else serves it at once. The
// returned function removes the sockets first, and only those Serve made, so that a namespace
// started under the same name once they're gone keeps its own; exec.sock goes before api.sock, as
// create starts a new daemon only once api.sock is gone.
func Serve(root paths.RootDir, name string, d *daemon.Daemon) (func(), error) {
	dir := root.Namespace(name)
	if err := os.MkdirAll(string(dir), 0o700); err != nil {
		return nil, err
	}

	path, execPath := dir.APISocket(), dir.ExecSocket()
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

	server := &http.Server{
		Handler:           handler(d),
		ReadHeaderTimeout: requestTimeout,
		IdleTimeout:       requestTimeout,
	}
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
	if conn, err := unixsocket.Dial(context.Background(), "unix", path); err == nil {
		conn.Close()
		return fmt.Errorf("a namespace called %s is already running", name)
	}

	_ = os.Remove(path)
	_ = os.Remove(execPath)

	return nil
}

// listen listens on a new Unix socket at `path`, and returns the socket as it is on disk. The
// listener leaves the socket when it closes, for Serve to remove.
func listen(network, path string) (*net.UnixListener, os.FileInfo, error) {
	listener, err := unixsocket.Listen(network, path)
	if err != nil {
		return nil, nil, err
	}

	info, err := os.Stat(path)
	if err != nil {
		listener.Close()
		return nil, nil, err
	}

	return listener, info, nil
}

// removeIfSame removes the socket at `path` if it's still `socket`, and not one a namespace
// started since under the same name made.
func removeIfSame(path string, socket os.FileInfo) {
	if unixsocket.IsSame(path, socket) {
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

	mux.HandleFunc("GET /v1/namespace", func(w http.ResponseWriter, _ *http.Request) {
		reply(w, d.Get())
	})
	mux.HandleFunc("PATCH /v1/namespace", addRoutes(d))
	mux.HandleFunc("DELETE /v1/namespace", func(w http.ResponseWriter, _ *http.Request) {
		reply(w, struct{}{})

		go d.Close()
	})
	mux.HandleFunc("/v1/namespace", methodNotAllowed("GET, PATCH, DELETE"))

	mux.HandleFunc("DELETE /v1/namespace/routes", removeRoutes(d))
	mux.HandleFunc("/v1/namespace/routes", methodNotAllowed("DELETE"))

	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		replyError(w, http.StatusNotFound, fmt.Errorf("no %s in the API", r.URL.Path))
	})

	return cleanPaths(mux)
}

// cleanPaths answers a request whose path isn't clean, such as //v1/namespace, with a 404 in JSON,
// where ServeMux would redirect it with an HTML page.
func cleanPaths(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Cleans the path to match API routes, not to read files.
		// nosemgrep: go.lang.security.filepath-clean-misuse.filepath-clean-misuse
		if clean := path.Clean(r.URL.Path); clean != r.URL.Path {
			replyError(
				w,
				http.StatusNotFound,
				fmt.Errorf("no %s in the API: use %s", r.URL.Path, clean),
			)

			return
		}

		next.ServeHTTP(w, r)
	})
}

// addRoutes adds the routes of the spec in the request to the namespace's, each in place of the
// route of its name.
func addRoutes(d *daemon.Daemon) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var spec api.NamespaceSpec
		if err := api.Decode(http.MaxBytesReader(w, r.Body, maxBody), &spec); err != nil {
			replyDecodeError(w, err)
			return
		}

		if err := d.AddRoutes(spec); err != nil {
			replyError(w, http.StatusUnprocessableEntity, err)
			return
		}

		reply(w, d.Get())
	}
}

// removeRoutes removes the routes the request names, and answers 404 if the namespace has no route
// of one of the names.
func removeRoutes(d *daemon.Daemon) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var request api.RemoveRoutesRequest
		if err := api.Decode(http.MaxBytesReader(w, r.Body, maxBody), &request); err != nil {
			replyDecodeError(w, err)
			return
		}

		if len(request.Names) == 0 {
			replyError(w, http.StatusUnprocessableEntity, errors.New("give the routes' names"))
			return
		}

		err := d.RemoveRoutes(request.Names)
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
	writeJSON(w, http.StatusOK, v)
}

// replyError writes `err` as JSON, {"error": "..."}, with `status`.
func replyError(w http.ResponseWriter, status int, err error) {
	writeJSON(w, status, map[string]string{"error": err.Error()})
}

// writeJSON writes `v` as JSON with `status`, or the error that encoding it gave with a 500.
func writeJSON(w http.ResponseWriter, status int, v any) {
	data, err := json.Marshal(v)
	if err != nil {
		status = http.StatusInternalServerError
		data, _ = json.Marshal(map[string]string{"error": err.Error()})
	}

	w.Header().Set("Content-Type", "application/json")
	w.Header().Set(api.VersionHeader, api.Version())
	w.WriteHeader(status)
	// The body is JSON, sent as application/json.
	// nosemgrep: go.lang.security.audit.xss.no-direct-write-to-responsewriter.no-direct-write-to-responsewriter
	_, _ = w.Write(append(data, '\n'))
}

// replyDecodeError says why the request's body couldn't be read: 413 if it's too large, and 400
// otherwise.
func replyDecodeError(w http.ResponseWriter, err error) {
	tooLarge, isTooLarge := errors.AsType[*http.MaxBytesError](err)

	switch {
	case isTooLarge:
		replyError(
			w,
			http.StatusRequestEntityTooLarge,
			fmt.Errorf("the request body is over %d bytes", tooLarge.Limit),
		)
	case errors.Is(err, api.ErrEmpty):
		replyError(w, http.StatusBadRequest, errors.New("the request has no body"))
	default:
		replyError(w, http.StatusBadRequest, fmt.Errorf("the request body: %w", err))
	}
}

// methodNotAllowed answers that a request's method isn't one of `allowed`.
func methodNotAllowed(allowed string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Allow", allowed)
		replyError(
			w,
			http.StatusMethodNotAllowed,
			fmt.Errorf("%s %s isn't allowed: use %s", r.Method, r.URL.Path, allowed),
		)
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
		_ = process.Signal(syscall.SIGKILL)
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

// forwardSignals passes the client's signals on to `process`'s process group, as a terminal does,
// and kills the group with SIGKILL if the client goes away before `exited` closes: a client killed
// with SIGKILL can't pass that on, and a SIGHUP would leave processes that ignore it running.
func forwardSignals(conn *net.UnixConn, process *netns.Process, exited <-chan struct{}) {
	for {
		var message api.ExecSignal
		if _, err := seqpacket.ReceiveUnix(conn, &message); err != nil {
			select {
			case <-exited:
			default:
				_ = process.Signal(syscall.SIGKILL)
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
