//go:build linux || darwin

package server

import (
	"context"
	"fmt"
	"net"
	"os"

	"github.com/orianna-ai/network-namespace/internal/unixsocket"
)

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
