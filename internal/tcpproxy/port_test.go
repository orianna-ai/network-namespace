//go:build linux

package tcpproxy

import (
	"errors"
	"net"
	"syscall"
	"testing"
	"time"
)

// TestServe checks that serve accepts again after an error other than the listener closing, and
// returns once it closes.
func TestServe(t *testing.T) {
	tests := []struct {
		name string

		// errs are the errors Accept returns before it returns a connection.
		errs []error
	}{
		{name: "no error"},
		{name: "out of file descriptors", errs: []error{syscall.EMFILE}},
		{name: "two errors", errs: []error{syscall.EMFILE, errors.New("other")}},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			client, server := net.Pipe()
			defer client.Close()

			listener := &fakeListener{errs: test.errs, conn: server}
			handled := make(chan net.Conn, 1)
			served := make(chan struct{})

			go func() {
				serve(listener, func(conn net.Conn) { handled <- conn })
				close(served)
			}()

			select {
			case conn := <-handled:
				if conn != server {
					t.Errorf("handled %v, want the accepted connection", conn)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("serve didn't handle the connection")
			}

			select {
			case <-served:
			case <-time.After(5 * time.Second):
				t.Error("serve didn't return once the listener closed")
			}
		})
	}
}

// fakeListener returns its errors from Accept, then its connection, then net.ErrClosed.
type fakeListener struct {
	// errs are the errors Accept returns first.
	errs []error

	// conn is the connection Accept returns once the errors are spent, if not nil.
	conn net.Conn
}

// Accept returns the next error, then the connection, then net.ErrClosed.
func (f *fakeListener) Accept() (net.Conn, error) {
	if len(f.errs) > 0 {
		err := f.errs[0]
		f.errs = f.errs[1:]

		return nil, err
	}

	if f.conn != nil {
		conn := f.conn
		f.conn = nil

		return conn, nil
	}

	return nil, net.ErrClosed
}

// Close does nothing.
func (*fakeListener) Close() error { return nil }

// Addr is the zero TCP address.
func (*fakeListener) Addr() net.Addr { return &net.TCPAddr{} }
