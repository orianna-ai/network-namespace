package netstack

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

		if closer, ok := dst.(interface{ CloseWrite() error }); ok {
			_ = closer.CloseWrite()
		} else {
			dst.Close()
		}

		done <- struct{}{}
	}
	go copyHalf(a, b)
	go copyHalf(b, a)

	<-done
	<-done
}
