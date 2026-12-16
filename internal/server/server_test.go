//go:build linux

package server

import (
	"context"
	"errors"
	"net"
	"testing"
	"time"

	"github.com/orianna-ai/network-namespace/internal/paths"
	"github.com/orianna-ai/network-namespace/internal/unixsocket"
)

// TestSilentConnectionsClose checks that a connection that sends no request is closed once
// requestTimeout passes, on the API socket and the exec socket.
func TestSilentConnectionsClose(t *testing.T) {
	requestTimeout = 100 * time.Millisecond

	root := t.TempDir()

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
		{name: "api", network: "unix", path: paths.APISocket(root, "web")},
		{name: "exec", network: "unixpacket", path: paths.ExecSocket(root, "web")},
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
