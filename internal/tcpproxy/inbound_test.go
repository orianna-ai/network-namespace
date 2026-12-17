//go:build linux

package tcpproxy

import (
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/orianna-ai/network-namespace/internal/api"
)

// TestSetKeepsAndRetargets checks that setting the same route again keeps the host port it was
// given, that naming that host port with another port inside retargets it, and that a set that
// fails, as one of its ports is taken, changes nothing.
func TestSetKeepsAndRetargets(t *testing.T) {
	inbound := NewInbound(echoNamespace{})
	defer inbound.Close()

	first, err := inbound.Set([]api.FromHost{{ExternalIP: "127.0.0.1", InternalPort: 3000}})
	if err != nil {
		t.Fatal(err)
	}

	port := first[0].ExternalPort

	again, err := inbound.Set([]api.FromHost{{ExternalIP: "127.0.0.1", InternalPort: 3000}})
	if err != nil || again[0].ExternalPort != port {
		t.Fatalf("setting it again: %+v, %v; want host port %d", again, err, port)
	}

	retarget := []api.FromHost{{ExternalIP: "127.0.0.1", ExternalPort: port, InternalPort: 4000}}
	if _, err := inbound.Set(retarget); err != nil {
		t.Fatal(err)
	}

	expectReaches(t, at("127.0.0.1", port), "4000")

	taken := takenPort(t)
	if _, err := inbound.Set([]api.FromHost{
		{ExternalIP: "127.0.0.1", ExternalPort: taken, InternalPort: 1},
	}); err == nil {
		t.Fatal("setting a taken port succeeded")
	}

	expectReaches(t, at("127.0.0.1", port), "4000")
}

// TestSetSamePortOnTwoAddresses checks that routes on the same host port at different addresses
// are separate routes, and that removing one leaves the other.
func TestSetSamePortOnTwoAddresses(t *testing.T) {
	inbound := NewInbound(echoNamespace{})
	defer inbound.Close()

	port := freePort(t)
	two := []api.FromHost{
		{ExternalIP: "127.0.0.1", ExternalPort: port, InternalPort: 3000},
		{ExternalIP: "127.0.0.2", ExternalPort: port, InternalPort: 4000},
	}

	if _, err := inbound.Set(two); err != nil {
		t.Fatal(err)
	}

	expectReaches(t, at("127.0.0.1", port), "3000")
	expectReaches(t, at("127.0.0.2", port), "4000")

	if _, err := inbound.Set(two[1:]); err != nil {
		t.Fatal(err)
	}

	expectNotReached(t, at("127.0.0.1", port))
	expectReaches(t, at("127.0.0.2", port), "4000")
}

// TestFailedSetKeepsMovedPort checks that a set that moves a port to all addresses, and fails,
// leaves the port where it was: when another of its routes can't listen, and when the move itself
// can't. Once the port is free, the move succeeds.
func TestFailedSetKeepsMovedPort(t *testing.T) {
	inbound := NewInbound(echoNamespace{})
	defer inbound.Close()

	port := freePort(t)
	if _, err := inbound.Set([]api.FromHost{
		{ExternalIP: "127.0.0.1", ExternalPort: port, InternalPort: 3000},
	}); err != nil {
		t.Fatal(err)
	}

	moved := api.FromHost{ExternalIP: "0.0.0.0", ExternalPort: port, InternalPort: 3000}
	taken := api.FromHost{
		ExternalIP:   "127.0.0.1",
		ExternalPort: takenPort(t),
		InternalPort: 4000,
	}

	if _, err := inbound.Set([]api.FromHost{moved, taken}); err == nil {
		t.Fatal("setting a taken port succeeded")
	}

	expectReaches(t, at("127.0.0.1", port), "3000")

	other := listenOn(t, at("127.0.0.2", port))

	if _, err := inbound.Set([]api.FromHost{moved}); err == nil {
		t.Fatal("moving onto a taken port succeeded")
	}

	expectReaches(t, at("127.0.0.1", port), "3000")

	other.Close()

	if _, err := inbound.Set([]api.FromHost{moved}); err != nil {
		t.Fatalf("moving once the port is free: %v", err)
	}

	expectReaches(t, at("127.0.0.1", port), "3000")
}

// TestSetClosesRemovedRoutesConnections checks that removing a route closes the connections open
// through it, on the host's side and inside, and leaves the other routes' connections open, as
// does a set that fails.
func TestSetClosesRemovedRoutesConnections(t *testing.T) {
	inside := holdNamespace{conns: make(chan net.Conn, 2)}

	inbound := NewInbound(inside)
	defer inbound.Close()

	routes, err := inbound.Set([]api.FromHost{
		{ExternalIP: "127.0.0.1", InternalPort: 3000},
		{ExternalIP: "127.0.0.1", InternalPort: 4000},
	})
	if err != nil {
		t.Fatal(err)
	}

	removed, removedInside := hold(t, inside, routes[0].ExternalPort)
	kept, keptInside := hold(t, inside, routes[1].ExternalPort)

	taken := takenPort(t)
	if _, err := inbound.Set([]api.FromHost{
		routes[1],
		{ExternalIP: "127.0.0.1", ExternalPort: taken, InternalPort: 5000},
	}); err == nil {
		t.Fatal("setting a taken port succeeded")
	}

	if isClosed(removed) {
		t.Fatal("a set that failed closed a connection")
	}

	if _, err := inbound.Set(routes[1:]); err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name   string
		conn   net.Conn
		closed bool
	}{
		{"the removed route's, on the host", removed, true},
		{"the removed route's, inside", removedInside, true},
		{"the kept route's, on the host", kept, false},
		{"the kept route's, inside", keptInside, false},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if closed := isClosed(test.conn); closed != test.closed {
				t.Errorf("closed: %v, want %v", closed, test.closed)
			}
		})
	}
}

// holdNamespace keeps every connection open, and passes its inside end to conns.
type holdNamespace struct {
	// conns receives the inside end of each connection.
	conns chan net.Conn
}

// Dial passes the inside end of a new connection to conns, and returns the other end.
func (h holdNamespace) Dial(uint16) (net.Conn, error) {
	insideEnd, outsideEnd := net.Pipe()
	h.conns <- insideEnd

	return outsideEnd, nil
}

// Listen fails, as nothing listens inside.
func (holdNamespace) Listen(string) (net.Listener, error) { return nil, errors.New("no listen") }

// hold connects to `port` on the host's loopback, and returns the connection and its end inside
// `inside`.
func hold(t *testing.T, inside holdNamespace, port uint16) (net.Conn, net.Conn) {
	t.Helper()

	conn, err := net.Dial("tcp", at("127.0.0.1", port))
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { conn.Close() })

	select {
	case insideEnd := <-inside.conns:
		return conn, insideEnd
	case <-time.After(5 * time.Second):
		t.Fatal("the connection didn't reach inside")
		return nil, nil
	}
}

// isClosed reports whether reading `conn` finds it closed within a second.
func isClosed(conn net.Conn) bool {
	_ = conn.SetReadDeadline(time.Now().Add(time.Second))

	_, err := conn.Read(make([]byte, 1))

	return err != nil && !errors.Is(err, os.ErrDeadlineExceeded)
}

// echoNamespace answers every connection with the port inside it was dialed on.
type echoNamespace struct{}

// Dial returns a connection that answers with `port`, then closes.
func (echoNamespace) Dial(port uint16) (net.Conn, error) {
	inside, outside := net.Pipe()

	go func() {
		_, _ = fmt.Fprint(inside, port)
		inside.Close()
	}()

	return outside, nil
}

// Listen fails, as nothing listens inside.
func (echoNamespace) Listen(string) (net.Listener, error) { return nil, errors.New("no listen") }

// expectReaches checks that `address` on the host reaches the port `want` inside.
func expectReaches(t *testing.T, address, want string) {
	t.Helper()

	if got, err := reach(address); err != nil || got != want {
		t.Errorf("%s reaches %q, %v; want %s", address, got, err, want)
	}
}

// expectNotReached checks that `address` on the host reaches no port inside.
func expectNotReached(t *testing.T, address string) {
	t.Helper()

	if got, err := reach(address); err == nil {
		t.Errorf("%s reaches %s, want nothing", address, got)
	}
}

// reach returns the port inside that `address` on the host reaches.
func reach(address string) (string, error) {
	conn, err := net.Dial("tcp", address)
	if err != nil {
		return "", err
	}
	defer conn.Close()

	reply, err := io.ReadAll(conn)

	return string(reply), err
}

// takenPort is a port that a listener on 127.0.0.1 holds until the test ends.
func takenPort(t *testing.T) uint16 {
	t.Helper()

	return uint16(listenOn(t, at("127.0.0.1", 0)).Addr().(*net.TCPAddr).Port)
}

// freePort is a port free on the host's loopback addresses.
func freePort(t *testing.T) uint16 {
	t.Helper()

	l := listenOn(t, at("127.0.0.1", 0))
	defer l.Close()

	return uint16(l.Addr().(*net.TCPAddr).Port)
}

// listenOn listens on `address` until the test ends.
func listenOn(t *testing.T, address string) net.Listener {
	t.Helper()

	l, err := net.Listen("tcp", address)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { l.Close() })

	return l
}

// at joins `ip` and `port` into an address.
func at(ip string, port uint16) string {
	return net.JoinHostPort(ip, strconv.Itoa(int(port)))
}
