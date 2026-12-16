//go:build linux

package dockerproxy

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"path/filepath"
	"testing"
	"time"
)

// TestTunnelPassesOnlyUpgrades checks that a request on a connection whose upgrade the daemon
// refused still goes through the proxy, rather than straight to the daemon.
func TestTunnelPassesOnlyUpgrades(t *testing.T) {
	proxy, docker, _ := newProxy(t)
	address := startProxy(t, proxy)

	conn, err := net.Dial("tcp", address)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()

	create := `{"HostConfig":{"PortBindings":{"80/tcp":[{"HostIp":"10.0.0.5"}]}}}`
	_, _ = fmt.Fprintf(conn,
		"POST /containers/gone/attach HTTP/1.1\r\nHost: docker\r\nConnection: Upgrade\r\n"+
			"Upgrade: tcp\r\nContent-Length: 0\r\n\r\n"+
			"POST /containers/create HTTP/1.1\r\nHost: docker\r\n"+
			"Content-Type: application/json\r\nContent-Length: %d\r\n\r\n%s",
		len(create), create)

	reader := bufio.NewReader(conn)
	for _, want := range []int{http.StatusNotFound, http.StatusBadRequest} {
		_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))

		response, err := http.ReadResponse(reader, nil)
		if err != nil {
			t.Fatal(err)
		}

		_, _ = io.Copy(io.Discard, response.Body)
		response.Body.Close()

		if response.StatusCode != want {
			t.Errorf("got %d, want %d", response.StatusCode, want)
		}
	}

	if passed := docker.passed(); len(passed) != 0 {
		t.Errorf("the daemon got %q", passed)
	}
}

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
