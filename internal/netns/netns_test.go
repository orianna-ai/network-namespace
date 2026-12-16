package netns

import (
	"net"
	"os"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// socket opens an unconnected TCP socket, as the helper does.
func socket(t *testing.T) *os.File {
	t.Helper()

	fd, err := unix.Socket(unix.AF_INET, unix.SOCK_STREAM|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}

	file := os.NewFile(uintptr(fd), "socket")

	t.Cleanup(func() { file.Close() })

	return file
}

// Connections that are accepted at once connect at once, and refused ones fail.
func TestConnect(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()

	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}

			_, _ = c.Write([]byte("ok"))
			c.Close()
		}
	}()

	address := l.Addr().(*net.TCPAddr).AddrPort()

	for range 100 {
		start := time.Now()

		conn, err := connect(socket(t), address, 5*time.Second)
		if err != nil {
			t.Fatal(err)
		}

		reply := make([]byte, 2)
		if _, err := conn.Read(reply); err != nil || string(reply) != "ok" {
			t.Fatalf("read %q, %v", reply, err)
		}

		conn.Close()

		if took := time.Since(start); took > time.Second {
			t.Fatalf("connecting took %s", took)
		}
	}

	l.Close()

	if _, err := connect(socket(t), address, 5*time.Second); err == nil {
		t.Error("connected to a closed port")
	}
}
