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

// TestAcceptsLocalhost checks that a socket on 127.0.0.1 or a wildcard address accepts connections
// to 127.0.0.1, and one on another address doesn't.
func TestAcceptsLocalhost(t *testing.T) {
	tests := []struct {
		name    string
		address string
		want    bool
	}{
		{name: "localhost", address: "127.0.0.1", want: true},
		{name: "IPv4 wildcard", address: "0.0.0.0", want: true},
		{name: "IPv6 wildcard", address: "::", want: true},
		{name: "another loopback address", address: "127.0.0.2", want: false},
		{name: "IPv6 loopback", address: "::1", want: false},
		{name: "the namespace's address", address: "192.168.127.2", want: false},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			l := Listener{Address: netip.MustParseAddr(test.address), Port: 80}
			if got := l.AcceptsLocalhost(); got != test.want {
				t.Errorf("AcceptsLocalhost() = %v, want %v", got, test.want)
			}
		})
	}
}
