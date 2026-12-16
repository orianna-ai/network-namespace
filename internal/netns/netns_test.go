//go:build linux

package netns

import (
	"net"
	"net/netip"
	"os"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// socket opens an unconnected TCP socket of `family`, as the helper does.
func socket(t *testing.T, family int) *os.File {
	t.Helper()

	fd, err := unix.Socket(family, unix.SOCK_STREAM|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}

	file := os.NewFile(uintptr(fd), "socket")

	t.Cleanup(func() { file.Close() })

	return file
}

// Connections that are accepted at once connect at once, and refused ones fail.
func TestConnect(t *testing.T) {
	testConnect(t, "127.0.0.1:0", unix.AF_INET)
}

// The same holds over IPv6, where the host has it.
func TestConnectIPv6(t *testing.T) {
	testConnect(t, "[::1]:0", unix.AF_INET6)
}

// testConnect connects to a listener on `listen` 100 times, checking that each connection is quick
// and carries data, then checks that connecting fails once the listener is closed.
func testConnect(t *testing.T, listen string, family int) {
	t.Helper()

	l, err := net.Listen("tcp", listen)
	if err != nil {
		t.Skipf("can't listen on %s: %v", listen, err)
	}
	defer l.Close()

	go serveOK(l)

	address := l.Addr().(*net.TCPAddr).AddrPort()

	for range 100 {
		start := time.Now()

		readOK(t, socket(t, family), address)

		if took := time.Since(start); took > time.Second {
			t.Fatalf("connecting took %s", took)
		}
	}

	l.Close()

	if _, err := connect(socket(t, family), address, 5*time.Second); err == nil {
		t.Error("connected to a closed port")
	}
}

// serveOK writes "ok" on each connection `l` accepts, until `l` is closed.
func serveOK(l net.Listener) {
	for {
		c, err := l.Accept()
		if err != nil {
			return
		}

		_, _ = c.Write([]byte("ok"))
		c.Close()
	}
}

// readOK connects `socket` to `address` and checks that it reads "ok".
func readOK(t *testing.T, socket *os.File, address netip.AddrPort) {
	t.Helper()

	conn, err := connect(socket, address, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()

	reply := make([]byte, 2)
	if _, err := conn.Read(reply); err != nil || string(reply) != "ok" {
		t.Fatalf("read %q, %v", reply, err)
	}
}
