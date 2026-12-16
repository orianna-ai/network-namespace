//go:build linux

package dockerproxy

import (
	"bufio"
	"fmt"
	"io"
	"net"
	"net/http"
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
