//go:build linux

package tcpproxy

import (
	"errors"
	"io"
	"net"
	"path/filepath"
	"testing"
	"time"
)

// TestCloseWrite checks that closeWrite half-closes TCP and Unix connections alike: the other end
// reads EOF, and can still write back. A Docker daemon on a Unix socket sees a container's stdin
// end this way, as when `echo hi | docker run -i IMAGE cat` closes its input.
func TestCloseWrite(t *testing.T) {
	tests := []struct {
		name    string
		network string
		address string
	}{
		{name: "tcp", network: "tcp", address: "127.0.0.1:0"},
		{name: "unix", network: "unix", address: filepath.Join(t.TempDir(), "s")},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			listener, err := net.Listen(test.network, test.address)
			if err != nil {
				t.Fatal(err)
			}
			defer listener.Close()

			client, err := net.Dial(test.network, listener.Addr().String())
			if err != nil {
				t.Fatal(err)
			}
			defer client.Close()

			server, err := listener.Accept()
			if err != nil {
				t.Fatal(err)
			}
			defer server.Close()

			closeWrite(client)

			_ = server.SetReadDeadline(time.Now().Add(5 * time.Second))
			if _, err := server.Read(make([]byte, 1)); !errors.Is(err, io.EOF) {
				t.Fatalf("server read %v, want EOF", err)
			}

			if _, err := server.Write([]byte("x")); err != nil {
				t.Errorf("server couldn't write back: %v", err)
			}
		})
	}
}

// BenchmarkPipe measures how fast Pipe copies between two TCP connections on localhost, the copy
// every route's connections go through.
func BenchmarkPipe(b *testing.B) {
	client, proxyFront := tcpPair(b)
	proxyBack, server := tcpPair(b)

	go Pipe(proxyFront, proxyBack)

	go func() {
		_, _ = io.Copy(io.Discard, server)
	}()

	zeros := make([]byte, 1<<20)

	b.SetBytes(int64(len(zeros)))

	for b.Loop() {
		if _, err := client.Write(zeros); err != nil {
			b.Fatal(err)
		}
	}
}

// tcpPair is both ends of a TCP connection on localhost, which close when the benchmark ends.
func tcpPair(b *testing.B) (net.Conn, net.Conn) {
	b.Helper()

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		b.Fatal(err)
	}
	defer listener.Close()

	dialed, err := net.Dial("tcp", listener.Addr().String())
	if err != nil {
		b.Fatal(err)
	}

	accepted, err := listener.Accept()
	if err != nil {
		b.Fatal(err)
	}

	b.Cleanup(func() {
		dialed.Close()
		accepted.Close()
	})

	return dialed, accepted
}
