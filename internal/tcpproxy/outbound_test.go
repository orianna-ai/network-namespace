//go:build linux

package tcpproxy

import (
	"errors"
	"net"
	"net/netip"
	"testing"
	"time"
)

// TestAdd checks that adding a port its owner has already keeps it, and that another owner can't
// take it.
func TestAdd(t *testing.T) {
	tests := []struct {
		name    string
		owner   string
		wantErr bool
	}{
		{name: "same owner", owner: "a", wantErr: false},
		{name: "another owner", owner: "b", wantErr: true},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			outbound := NewOutbound(loopbackNamespace{})
			defer outbound.RemoveAll()

			port, target := freePort(t), netip.MustParseAddrPort("127.0.0.1:1")
			if err := outbound.Add(port, target, "a"); err != nil {
				t.Fatal(err)
			}

			err := outbound.Add(port, target, test.owner)
			if gotErr := err != nil; gotErr != test.wantErr {
				t.Errorf("Add: %v, want an error: %v", err, test.wantErr)
			}
		})
	}
}

// TestRemoveClosesConnections checks that removing ports closes the connections open through them,
// on both sides, and leaves the other ports' connections open.
func TestRemoveClosesConnections(t *testing.T) {
	tests := []struct {
		name string

		// remove removes ports.
		remove func(outbound *Outbound)

		// closed is whether a's and b's connections end up closed.
		closed map[string]bool
	}{
		{
			name:   "RemoveOwner",
			remove: func(outbound *Outbound) { outbound.RemoveOwner("a") },
			closed: map[string]bool{"a": true, "b": false},
		},
		{
			name:   "RemoveAll",
			remove: (*Outbound).RemoveAll,
			closed: map[string]bool{"a": true, "b": true},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			target := holdListener(t)

			outbound := NewOutbound(loopbackNamespace{})
			defer outbound.RemoveAll()

			conns := map[string][2]net.Conn{}

			for _, owner := range []string{"a", "b"} {
				port := freePort(t)
				if err := outbound.Add(port, target.address, owner); err != nil {
					t.Fatal(err)
				}

				conns[owner] = target.connect(t, port)
			}

			test.remove(outbound)

			for owner, pair := range conns {
				for i, side := range []string{"inside", "on the host"} {
					if closed := isClosed(pair[i]); closed != test.closed[owner] {
						t.Errorf("%s's connection %s closed: %v, want %v",
							owner, side, closed, test.closed[owner])
					}
				}
			}
		})
	}
}

// loopbackNamespace listens on the host's loopback, which stands in for localhost inside.
type loopbackNamespace struct{}

// Dial fails, as the outbound proxy never dials inside.
func (loopbackNamespace) Dial(uint16) (net.Conn, error) { return nil, errors.New("no dial") }

// Listen listens on `address` on the host.
func (loopbackNamespace) Listen(address string) (net.Listener, error) {
	return net.Listen("tcp", address)
}

// heldTarget is a port on the host that keeps every connection to it open.
type heldTarget struct {
	// address is where it listens.
	address netip.AddrPort

	// conns receives the host's end of each connection.
	conns chan net.Conn
}

// holdListener listens on the host's loopback until the test ends, and keeps every connection open.
func holdListener(t *testing.T) heldTarget {
	t.Helper()

	listener := listenOn(t, at("127.0.0.1", 0))
	target := heldTarget{
		address: listener.Addr().(*net.TCPAddr).AddrPort(),
		conns:   make(chan net.Conn, 4),
	}

	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}

			t.Cleanup(func() { conn.Close() })

			target.conns <- conn
		}
	}()

	return target
}

// connect connects to `port` inside, and returns the connection and its end on the host.
func (h heldTarget) connect(t *testing.T, port uint16) [2]net.Conn {
	t.Helper()

	conn, err := net.Dial("tcp", at("127.0.0.1", port))
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { conn.Close() })

	select {
	case hostEnd := <-h.conns:
		return [2]net.Conn{conn, hostEnd}
	case <-time.After(5 * time.Second):
		t.Fatal("the connection didn't reach the host")
		return [2]net.Conn{}
	}
}
