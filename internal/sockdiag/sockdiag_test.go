//go:build linux

package sockdiag

import (
	"net"
	"net/netip"
	"slices"
	"testing"
)

// Sockets lists a listening socket, and not the sockets of connections to it.
func TestSockets(t *testing.T) {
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

	sockets, err := Sockets()
	if err != nil {
		t.Fatal(err)
	}

	listener := Socket{Address: netip.MustParseAddr("127.0.0.1"), Port: port(l.Addr())}
	if !slices.Contains(sockets, listener) {
		t.Errorf("Sockets() = %v, want %v in it", sockets, listener)
	}

	client := port(conn.LocalAddr())
	if slices.ContainsFunc(sockets, func(s Socket) bool { return s.Port == client }) {
		t.Errorf("Sockets() = %v, want the connection's port %d left out", sockets, client)
	}
}

// port is the port of a TCP address.
func port(addr net.Addr) uint16 {
	return uint16(addr.(*net.TCPAddr).Port)
}
