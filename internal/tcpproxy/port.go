//go:build linux || darwin

package tcpproxy

import (
	"errors"
	"log/slog"
	"net"
	"sync"
	"time"

	"github.com/orianna-ai/network-namespace/internal/netstack"
)

// port is a listening port, with the connections open through it.
type port struct {
	// listener listens on the port.
	listener net.Listener

	// mu guards conns and closed.
	mu sync.Mutex

	// conns are the connections open through the port, on both sides.
	conns map[net.Conn]bool

	// closed is whether the port was closed, after which it closes each connection it's given.
	closed bool
}

// newPort returns the port `listener` listens on, with no connections yet.
func newPort(listener net.Listener) *port {
	return &port{listener: listener, conns: map[net.Conn]bool{}}
}

// maxAcceptDelay bounds how long serve waits before it accepts again after an error.
const maxAcceptDelay = time.Second

// serve accepts connections on `listener` until it closes, and handles each one with `handle`.
// After another error, such as running out of file descriptors, it waits, twice as long each
// time up to maxAcceptDelay, and accepts again, as net/http does.
func serve(listener net.Listener, handle func(client net.Conn)) {
	var delay time.Duration

	for {
		client, err := listener.Accept()
		if errors.Is(err, net.ErrClosed) {
			return
		}

		if err != nil {
			delay = min(max(2*delay, 5*time.Millisecond), maxAcceptDelay)
			slog.Error("accept", "address", listener.Addr(), "retry_in", delay, "err", err)
			time.Sleep(delay)

			continue
		}

		delay = 0

		go handle(client)
	}
}

// handler pipes each connection to the port to a connection `dial` opens.
func (o *port) handler(dial func() (net.Conn, error)) func(client net.Conn) {
	return func(client net.Conn) { o.pipe(client, dial) }
}

// pipe pipes `client` to a connection `dial` opens, until both close or the port does.
func (o *port) pipe(client net.Conn, dial func() (net.Conn, error)) {
	if !o.track(client) {
		return
	}
	defer o.untrack(client)

	upstream, err := dial()
	if err != nil {
		return
	}

	if !o.track(upstream) {
		return
	}
	defer o.untrack(upstream)

	netstack.Pipe(client, upstream)
}

// track adds `conn` to the port's connections, or, if the port was closed, closes it and reports
// false.
func (o *port) track(conn net.Conn) bool {
	o.mu.Lock()
	defer o.mu.Unlock()

	if o.closed {
		_ = conn.Close()
		return false
	}

	o.conns[conn] = true

	return true
}

// untrack closes `conn`, and removes it from the port's connections.
func (o *port) untrack(conn net.Conn) {
	o.mu.Lock()
	defer o.mu.Unlock()

	_ = conn.Close()

	delete(o.conns, conn)
}

// close stops listening, and closes the connections open through the port.
func (o *port) close() {
	_ = o.listener.Close()

	o.mu.Lock()
	defer o.mu.Unlock()

	o.closed = true

	for conn := range o.conns {
		_ = conn.Close()
	}
}
