//go:build linux

// Package unixsocket listens on and dials Unix sockets at paths of any length. Linux refuses a
// socket path over 107 bytes, so each call opens the socket's folder and passes the kernel a short
// path through it, /proc/self/fd/N/NAME, which stays under 30 bytes wherever the folder is.
package unixsocket

import (
	"context"
	"fmt"
	"net"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"
)

// IsSame reports whether the file at `path` is still `socket`, as os.Stat gave it. A new socket
// can reuse a removed one's inode, so its modification time must match too.
func IsSame(path string, socket os.FileInfo) bool {
	current, err := os.Stat(path)

	return err == nil && os.SameFile(current, socket) && current.ModTime().Equal(socket.ModTime())
}

// Listen listens on a new socket at `path`. The listener leaves the socket on disk when it closes,
// as its own path through /proc/self/fd is gone by then.
func Listen(network, path string) (*net.UnixListener, error) {
	var listener *net.UnixListener

	err := throughFolder(path, func(short string) error {
		var err error

		listener, err = net.ListenUnix(network, &net.UnixAddr{Name: short, Net: network})

		return err
	})
	if err != nil {
		return nil, err
	}

	listener.SetUnlinkOnClose(false)

	return listener, nil
}

// Dial connects to the socket at `path`.
func Dial(ctx context.Context, network, path string) (*net.UnixConn, error) {
	var conn net.Conn

	err := throughFolder(path, func(short string) error {
		var (
			dialer net.Dialer
			err    error
		)

		conn, err = dialer.DialContext(ctx, network, short)

		return err
	})
	if err != nil {
		return nil, err
	}

	return conn.(*net.UnixConn), nil
}

// throughFolder calls `f` with a short path to `path`, through an open handle to its folder that
// stays open until `f` returns.
func throughFolder(path string, f func(short string) error) error {
	fd, err := unix.Open(filepath.Dir(path), unix.O_PATH|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return &net.OpError{Op: "open", Net: "unix", Err: fmt.Errorf("%s: %w", path, err)}
	}
	defer unix.Close(fd)

	return f(fmt.Sprintf("/proc/self/fd/%d/%s", fd, filepath.Base(path)))
}
