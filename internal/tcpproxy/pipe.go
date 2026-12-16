//go:build linux

package tcpproxy

import (
	"errors"
	"io"
	"log/slog"
	"net"
)

// Pipe copies between a and b until both directions finish, passing each half-close on.
func Pipe(a, b net.Conn) {
	done := make(chan struct{}, 2)

	copyHalf := func(dst, src net.Conn) {
		if _, err := io.Copy(dst, src); err != nil && !errors.Is(err, net.ErrClosed) {
			slog.Debug("copy", "err", err)
		}

		closeWrite(dst)

		done <- struct{}{}
	}
	go copyHalf(a, b)
	go copyHalf(b, a)

	<-done
	<-done
}

// closeWrite half-closes `conn`, a TCP or Unix connection, so that the other side reads the end of
// what was sent while it can still write back. A connection that can't half-close is closed.
func closeWrite(conn net.Conn) {
	if closer, ok := conn.(interface{ CloseWrite() error }); ok {
		_ = closer.CloseWrite()
	} else {
		_ = conn.Close()
	}
}
