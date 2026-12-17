//go:build linux

package server

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/orianna-ai/network-namespace/internal/paths"
	"github.com/orianna-ai/network-namespace/internal/unixsocket"
)

// TestSilentConnectionsClose checks that a connection that sends no request is closed once
// requestTimeout passes, on the API socket and the exec socket.
func TestSilentConnectionsClose(t *testing.T) {
	requestTimeout = 100 * time.Millisecond

	root := paths.RootDir(t.TempDir())

	closeAPI, err := Serve(root, "web", nil)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(closeAPI)

	tests := []struct {
		name    string
		network string
		path    string
	}{
		{name: "api", network: "unix", path: root.Namespace("web").APISocket()},
		{name: "exec", network: "unixpacket", path: root.Namespace("web").ExecSocket()},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			conn, err := unixsocket.Dial(context.Background(), test.network, test.path)
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()

			if err := conn.SetReadDeadline(time.Now().Add(5 * time.Second)); err != nil {
				t.Fatal(err)
			}

			if n, err := conn.Read(make([]byte, 1)); n != 0 || err == nil || isTimeout(err) {
				t.Errorf("read: %d, %v; want the server to close the connection", n, err)
			}
		})
	}
}

// isTimeout reports whether `err` is a timeout.
func isTimeout(err error) bool {
	netErr, ok := errors.AsType[net.Error](err)

	return ok && netErr.Timeout()
}

// TestHandlerRefuses checks that a request for a path the API doesn't have, or with a method its
// path doesn't take, gets the right status, with the error as JSON and the methods it takes.
func TestHandlerRefuses(t *testing.T) {
	tests := []struct {
		name       string
		method     string
		path       string
		wantStatus int
		wantAllow  string
	}{
		{
			name:       "the wrong method for the namespace",
			method:     http.MethodPost,
			path:       "/v1/namespace",
			wantStatus: http.StatusMethodNotAllowed,
			wantAllow:  "GET, PATCH, DELETE",
		},
		{
			name:       "the wrong method for the routes",
			method:     http.MethodGet,
			path:       "/v1/namespace/routes",
			wantStatus: http.StatusMethodNotAllowed,
			wantAllow:  "DELETE",
		},
		{
			name:       "a path that isn't in the API",
			method:     http.MethodGet,
			path:       "/v1/other",
			wantStatus: http.StatusNotFound,
		},
		{
			name:       "a path that isn't clean",
			method:     http.MethodGet,
			path:       "/v1//namespace",
			wantStatus: http.StatusNotFound,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			recorder := httptest.NewRecorder()
			handler(nil).ServeHTTP(recorder, httptest.NewRequest(test.method, test.path, nil))

			var body struct {
				Error string `json:"error"`
			}

			err := json.Unmarshal(recorder.Body.Bytes(), &body)
			if recorder.Code != test.wantStatus || err != nil || body.Error == "" {
				t.Errorf("got %d, %q; want %d with an error", recorder.Code, recorder.Body,
					test.wantStatus)
			}

			if allow := recorder.Header().Get("Allow"); allow != test.wantAllow {
				t.Errorf("Allow: %q, want %q", allow, test.wantAllow)
			}
		})
	}
}
