//go:build linux

package client

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/orianna-ai/network-namespace/internal/api"
	"github.com/orianna-ai/network-namespace/internal/paths"
	"github.com/orianna-ai/network-namespace/internal/unixsocket"
)

// TestDelete checks that Delete returns once the namespace's API socket is gone, and removes its
// folder unless a namespace of the same name has started in it meanwhile.
func TestDelete(t *testing.T) {
	tests := []struct {
		name string

		// restart is whether a new namespace of the same name starts as the old one ends.
		restart bool
	}{
		{name: "ends", restart: false},
		{name: "ends as a create starts it again", restart: true},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			root := paths.RootDir(t.TempDir())
			path := root.Namespace("web").APISocket()

			if err := os.MkdirAll(string(root.Namespace("web")), 0o700); err != nil {
				t.Fatal(err)
			}

			listener := listen(t, path)

			handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if err := os.Remove(path); err != nil {
					t.Error(err)
				}

				if test.restart {
					listen(t, path)
				}

				_, _ = w.Write([]byte("{}"))
			})

			server := &http.Server{Handler: handler, ReadHeaderTimeout: time.Second}
			go func() { _ = server.Serve(listener) }()

			t.Cleanup(func() { server.Close() })

			start := time.Now()

			if err := New(root, "web").Delete(t.Context()); err != nil {
				t.Fatalf("Delete: %v", err)
			}

			if elapsed := time.Since(start); elapsed > 5*time.Second {
				t.Fatalf("Delete took %s", elapsed)
			}

			_, err := os.Stat(string(root.Namespace("web")))
			if kept := err == nil; kept != test.restart {
				t.Errorf("folder kept: %v, want %v", kept, test.restart)
			}
		})
	}
}

// listen listens on a new socket at `path` until the test ends.
func listen(t *testing.T, path string) net.Listener {
	t.Helper()

	listener, err := unixsocket.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { listener.Close() })

	return listener
}

// TestCallNamesAnotherVersion checks that a call that fails against a daemon of another version
// says so, and a daemon of this version gives its own error.
func TestCallNamesAnotherVersion(t *testing.T) {
	tests := []struct {
		name    string
		version string
		want    string
	}{
		{"another version", "v0.0.1", "runs network-namespace v0.0.1, not dev; delete and"},
		{"an older daemon", "", "runs network-namespace of another version"},
		{"this version", "dev", "invalid character"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			root := paths.RootDir(t.TempDir())

			if err := os.MkdirAll(string(root.Namespace("web")), 0o700); err != nil {
				t.Fatal(err)
			}

			handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if test.version != "" {
					w.Header().Set(api.VersionHeader, test.version)
				}

				_, _ = w.Write([]byte("not JSON"))
			})

			listener := listen(t, root.Namespace("web").APISocket())
			server := &http.Server{Handler: handler, ReadHeaderTimeout: time.Second}

			go func() { _ = server.Serve(listener) }()

			t.Cleanup(func() { server.Close() })

			_, err := New(root, "web").Get(t.Context())
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Errorf("Get: %v, want an error with %q", err, test.want)
			}
		})
	}
}

// TestWaitListening checks that WaitListening returns once every port listens, and otherwise says
// why it stopped: its context ended, or the namespace did.
func TestWaitListening(t *testing.T) {
	tests := []struct {
		name string

		// serve is whether a namespace answers at all.
		serve bool

		// replies are the listening ports the namespace answers with, in turn, the last one again
		// and again.
		replies [][]uint16

		// ends is whether the namespace ends after its last reply.
		ends bool

		// want is in the error WaitListening returns, or empty if it returns none.
		want string

		// notRunning is whether the error is ErrNotRunning.
		notRunning bool
	}{
		{name: "listening", serve: true, replies: [][]uint16{{80, 3000, 8080}}},
		{
			name:    "listening later",
			serve:   true,
			replies: [][]uint16{{}, {8080}, {3000, 8080}},
		},
		{
			name:    "never listening",
			serve:   true,
			replies: [][]uint16{{80}, {8080}},
			want:    "web isn't listening on TCP port 3000: timed out",
		},
		{
			name:       "ending while waiting",
			serve:      true,
			replies:    [][]uint16{{}, {8080}},
			ends:       true,
			want:       "web ended while waiting for TCP port 3000: no namespace",
			notRunning: true,
		},
		{name: "not running", want: "web: no namespace", notRunning: true},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			root := paths.RootDir(t.TempDir())

			if err := os.MkdirAll(string(root.Namespace("web")), 0o700); err != nil {
				t.Fatal(err)
			}

			if test.serve {
				serveListening(t, root.Namespace("web").APISocket(), test.replies, test.ends)
			}

			ctx, cancel := context.WithTimeoutCause(t.Context(), time.Second,
				errors.New("timed out"))
			defer cancel()

			err := New(root, "web").WaitListening(ctx, []uint16{3000, 8080})
			if (err == nil) != (test.want == "") || err != nil &&
				!strings.Contains(err.Error(), test.want) {
				t.Errorf("WaitListening: %v, want an error with %q", err, test.want)
			}

			if errors.Is(err, ErrNotRunning) != test.notRunning {
				t.Errorf("WaitListening: %v, ErrNotRunning %v", err, test.notRunning)
			}
		})
	}
}

// serveListening serves a namespace's API at `path` whose gets answer with each of `replies` as its
// listening ports in turn, the last one again and again, or, if it `ends`, which then ends.
func serveListening(t *testing.T, path string, replies [][]uint16, ends bool) {
	t.Helper()

	listener := listen(t, path)
	calls := 0

	handler := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		ports := replies[min(calls, len(replies)-1)]
		calls++

		if ends && calls == len(replies) {
			_ = os.Remove(path)

			w.Header().Set("Connection", "close")
		}

		_ = json.NewEncoder(w).Encode(api.Namespace{
			Name:   "web",
			Status: &api.NamespaceStatus{ListeningPorts: ports},
		})
	})

	server := &http.Server{Handler: handler, ReadHeaderTimeout: time.Second}
	go func() { _ = server.Serve(listener) }()

	t.Cleanup(func() { server.Close() })
}

// TestPortList checks how a message lists ports.
func TestPortList(t *testing.T) {
	tests := []struct {
		name  string
		ports []uint16
		want  string
	}{
		{"one port", []uint16{3000}, "port 3000"},
		{"two ports", []uint16{3000, 8080}, "ports 3000, 8080"},
		{"three ports", []uint16{1, 2, 3}, "ports 1, 2, 3"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := portList(test.ports); got != test.want {
				t.Errorf("portList(%v) = %q, want %q", test.ports, got, test.want)
			}
		})
	}
}
