package client

import (
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"os"
	"testing"
	"time"

	"github.com/orianna-ai/network-namespace/internal/api"
	"github.com/orianna-ai/network-namespace/internal/paths"
	"github.com/orianna-ai/network-namespace/internal/unixsocket"
)

func TestListedJSON(t *testing.T) {
	tests := []struct {
		name   string
		listed Listed
		want   string
	}{
		{
			"running",
			Listed{Name: "web", Namespace: api.Namespace{Name: "web"}},
			`{"name":"web","routes":null}`,
		},
		{
			"not answering",
			Listed{Name: "web", Err: errors.New("timed out")},
			`{"name":"web","error":"timed out"}`,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got, err := json.Marshal(test.listed)
			if err != nil || string(got) != test.want {
				t.Errorf("json.Marshal = %s, %v; want %s", got, err, test.want)
			}
		})
	}
}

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
			root := t.TempDir()
			path := paths.APISocket(root, "web")

			if err := os.MkdirAll(paths.NamespaceDir(root, "web"), 0o700); err != nil {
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

			if err := New(root, "web").Delete(); err != nil {
				t.Fatalf("Delete: %v", err)
			}

			if elapsed := time.Since(start); elapsed > 5*time.Second {
				t.Fatalf("Delete took %s", elapsed)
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
