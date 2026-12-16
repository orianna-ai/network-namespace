//go:build linux

package sockdiag

import (
	"net"
	"net/netip"
	"slices"
	"testing"
)

// TestListeners checks that Listeners lists a listening socket, and not the sockets of
// connections to it.
func TestListeners(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()

	conn, err := net.Dial("tcp", l.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()

	listeners, err := Listeners()
	if err != nil {
		t.Fatal(err)
	}

	listener := Listener{Address: netip.MustParseAddr("127.0.0.1"), Port: port(l.Addr())}
	if !slices.Contains(listeners, listener) {
		t.Errorf("Listeners() = %v, want %v in it", listeners, listener)
	}

	client := port(conn.LocalAddr())
	if slices.ContainsFunc(listeners, func(s Listener) bool { return s.Port == client }) {
		t.Errorf("Listeners() = %v, want the connection's port %d left out", listeners, client)
	}
}

// port is the port of a TCP address.
func port(addr net.Addr) uint16 {
	return uint16(addr.(*net.TCPAddr).Port)
}
