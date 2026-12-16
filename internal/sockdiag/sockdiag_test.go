package sockdiag

import (
	"net"
	"net/netip"
	"testing"
)

func TestSockets(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()

	want := Socket{
		Address: netip.MustParseAddr("127.0.0.1"),
		Port:    uint16(l.Addr().(*net.TCPAddr).Port),
	}

	// A connection to it, which isn't listening, mustn't be listed.
	conn, err := net.Dial("tcp", l.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()

	local := uint16(conn.LocalAddr().(*net.TCPAddr).Port)

	sockets, err := Sockets()
	if err != nil {
		t.Fatal(err)
	}

	found := false

	for _, socket := range sockets {
		if socket == want {
			found = true
		}

		if socket.Port == local {
			t.Errorf("listed the connection's port %d", local)
		}
	}

	if !found {
		t.Errorf("Sockets() = %v, want %v in it", sockets, want)
	}
}
