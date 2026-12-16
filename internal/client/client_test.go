//go:build linux || darwin

package client

import (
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
			root := paths.Root(t.TempDir())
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
			root := paths.Root(t.TempDir())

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
