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

// TestConnect checks that connect connects at once to a listener that accepts at once, 100 times
// over, each connection carrying data, and fails once the listener is closed, over IPv4 and, where
// the host has it, IPv6.
func TestConnect(t *testing.T) {
	tests := []struct {
		name   string
		listen string
		family int
	}{
		{name: "IPv4", listen: "127.0.0.1:0", family: unix.AF_INET},
		{name: "IPv6", listen: "[::1]:0", family: unix.AF_INET6},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			l, err := net.Listen("tcp", test.listen)
			if err != nil {
				t.Skipf("can't listen on %s: %v", test.listen, err)
			}
			defer l.Close()

			go serveOK(l)

			address := l.Addr().(*net.TCPAddr).AddrPort()

			for range 100 {
				start := time.Now()

				readOK(t, socket(t, test.family), address)

				if took := time.Since(start); took > time.Second {
					t.Fatalf("connecting took %s", took)
				}
			}

			l.Close()

			if _, err := connect(socket(t, test.family), address, 5*time.Second); err == nil {
				t.Error("connected to a closed port")
			}
		})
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
