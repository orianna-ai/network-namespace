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
	"time"

	"github.com/orianna-ai/network-namespace/internal/api"
	"github.com/orianna-ai/network-namespace/internal/daemon"
	"github.com/orianna-ai/network-namespace/internal/unixsocket"
)

// maxBody is the largest request body the API reads.
const maxBody = 16 << 20

// requestTimeout is how long a caller has to send its request once it connects: an HTTP request's
// header, or an exec's request. One that sends nothing doesn't hold its connection forever.
var requestTimeout = 10 * time.Second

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

// handler serves the HTTP API. Every error is JSON: {"error": "..."}.
func handler(d *daemon.Daemon) http.Handler {
	mux := http.NewServeMux()

	mux.HandleFunc("/v1/namespace", func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			reply(w, d.Get())
		case http.MethodPut, http.MethodPatch:
			updateNamespace(w, r, d)
		case http.MethodDelete:
			reply(w, struct{}{})

			go d.Close()
		default:
			methodNotAllowed(w, r, "GET, PUT, PATCH, DELETE")
		}
	})

	mux.HandleFunc("/v1/namespace/routes", removeRoutes(d))

	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		replyError(w, http.StatusNotFound, fmt.Errorf("no %s in the API", r.URL.Path))
	})

	return cleanPaths(mux)
}

// cleanPaths answers a request whose path isn't clean, such as //v1/namespace, with a 404 in JSON,
// where ServeMux would redirect it with an HTML page.
func cleanPaths(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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

// updateNamespace changes the namespace to the spec in the request: PUT replaces its routes with
// the spec's, and PATCH adds the spec's routes to its own.
func updateNamespace(w http.ResponseWriter, r *http.Request, d *daemon.Daemon) {
	var spec api.NamespaceSpec
	if err := api.Decode(http.MaxBytesReader(w, r.Body, maxBody), &spec); err != nil {
		replyDecodeError(w, err)
		return
	}

	change := d.Replace
	if r.Method == http.MethodPatch {
		change = d.AddRoutes
	}

	if err := change(spec); err != nil {
		replyError(w, http.StatusUnprocessableEntity, err)
		return
	}

	reply(w, d.Get())
}

// removeRoutes removes routes: DELETE removes the routes that match the route it's given, as
// [api.Route.MatchesKey] has it, answers 404 if none does, and 422 if a setting it gives differs.
func removeRoutes(d *daemon.Daemon) http.HandlerFunc {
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
	w.Header().Set(api.VersionHeader, api.Version())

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
	w.Header().Set(api.VersionHeader, api.Version())
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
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

// methodNotAllowed says `r`'s method isn't one of `allowed`.
func methodNotAllowed(w http.ResponseWriter, r *http.Request, allowed string) {
	w.Header().Set("Allow", allowed)
	replyError(
		w,
		http.StatusMethodNotAllowed,
		fmt.Errorf("%s %s isn't allowed: use %s", r.Method, r.URL.Path, allowed),
	)
}
