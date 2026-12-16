//go:build linux || darwin

package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"path"
	"time"

	"github.com/orianna-ai/network-namespace/internal/api"
	"github.com/orianna-ai/network-namespace/internal/daemon"
)

// maxBody is the largest request body the API reads.
const maxBody = 16 << 20

// requestTimeout is how long a caller has to send its request once it connects: an HTTP request's
// header, or an exec's request. One that sends nothing doesn't hold its connection forever.
var requestTimeout = 10 * time.Second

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
