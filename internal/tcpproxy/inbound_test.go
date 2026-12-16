package tcpproxy

import (
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"testing"

	"github.com/orianna-ai/network-namespace/internal/api"
)

// Setting the same route again keeps the host port it was given. Naming that host port with
// another port inside retargets it. A set that fails, as one of its ports is taken, changes
// nothing.
func TestSetKeepsAndRetargets(t *testing.T) {
	f := NewInbound(echoNamespace{})
	defer f.Close()

	first, err := f.Set([]api.FromHost{{ExternalIP: "127.0.0.1", InternalPort: 3000}})
	if err != nil {
		t.Fatal(err)
	}

	port := first[0].ExternalPort

	again, err := f.Set([]api.FromHost{{ExternalIP: "127.0.0.1", InternalPort: 3000}})
	if err != nil || again[0].ExternalPort != port {
		t.Fatalf("setting it again: %+v, %v; want host port %d", again, err, port)
	}

	retarget := []api.FromHost{{ExternalIP: "127.0.0.1", ExternalPort: port, InternalPort: 4000}}
	if _, err := f.Set(retarget); err != nil {
		t.Fatal(err)
	}

	expectReaches(t, at("127.0.0.1", port), "4000")

	taken := takenPort(t)
	if _, err := f.Set([]api.FromHost{
		{ExternalIP: "127.0.0.1", ExternalPort: taken, InternalPort: 1},
	}); err == nil {
		t.Fatal("setting a taken port succeeded")
	}

	expectReaches(t, at("127.0.0.1", port), "4000")
}

// Routes on the same host port at different addresses are separate routes, and removing one
// leaves the other.
func TestSetSamePortOnTwoAddresses(t *testing.T) {
	f := NewInbound(echoNamespace{})
	defer f.Close()

	port := freePort(t)
	two := []api.FromHost{
		{ExternalIP: "127.0.0.1", ExternalPort: port, InternalPort: 3000},
		{ExternalIP: "127.0.0.2", ExternalPort: port, InternalPort: 4000},
	}

	if _, err := f.Set(two); err != nil {
		t.Fatal(err)
	}

	expectReaches(t, at("127.0.0.1", port), "3000")
	expectReaches(t, at("127.0.0.2", port), "4000")

	if _, err := f.Set(two[1:]); err != nil {
		t.Fatal(err)
	}

	expectNotReached(t, at("127.0.0.1", port))
	expectReaches(t, at("127.0.0.2", port), "4000")
}

// A set that moves a port to all addresses, and fails, leaves the port where it was: when another
// of its routes can't listen, and when the move itself can't. Once the port is free, the move
// succeeds.
func TestFailedSetKeepsMovedPort(t *testing.T) {
	f := NewInbound(echoNamespace{})
	defer f.Close()

	port := freePort(t)
	if _, err := f.Set([]api.FromHost{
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

	if _, err := f.Set([]api.FromHost{moved, taken}); err == nil {
		t.Fatal("setting a taken port succeeded")
	}

	expectReaches(t, at("127.0.0.1", port), "3000")

	other := listenOn(t, at("127.0.0.2", port))

	if _, err := f.Set([]api.FromHost{moved}); err == nil {
		t.Fatal("moving onto a taken port succeeded")
	}

	expectReaches(t, at("127.0.0.1", port), "3000")

	other.Close()

	if _, err := f.Set([]api.FromHost{moved}); err != nil {
		t.Fatalf("moving once the port is free: %v", err)
	}

	expectReaches(t, at("127.0.0.1", port), "3000")
}

// echoNamespace answers every connection with the port inside it was dialed on.
type echoNamespace struct{}

func (echoNamespace) Dial(port uint16) (net.Conn, error) {
	inside, outside := net.Pipe()

	go func() {
		_, _ = fmt.Fprint(inside, port)
		inside.Close()
	}()

	return outside, nil
}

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
