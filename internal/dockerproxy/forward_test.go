//go:build linux

package dockerproxy

import (
	"net"
	"net/netip"
	"slices"
	"testing"
	"time"

	"github.com/orianna-ai/network-namespace/internal/tcpproxy"
)

// TestStartSyncs checks that a proxy forwards the TCP ports of the namespace's running containers
// when it starts, and closes the forwards of containers that stopped.
func TestStartSyncs(t *testing.T) {
	proxy, _, outbound := newProxy(t)
	outbound.ports[9000] = tcpproxy.OutboundPort{Port: 9000, Owner: "stopped"}
	outbound.ports[8080] = tcpproxy.OutboundPort{Port: 8080, Owner: "mine"}

	startProxy(t, proxy)

	want := []tcpproxy.OutboundPort{{Port: 8080, Target: "127.0.0.2:8080", Owner: "mine"}}
	synced := func() bool { return slices.Equal(outbound.List(), want) }

	if !eventually(synced, 5*time.Second) {
		t.Errorf("got forwards %v, want %v", outbound.List(), want)
	}
}

// TestStartWithADockerHostThatIsNoURL checks that a proxy whose Docker host can't be parsed stops
// watching events, instead of panicking.
func TestStartWithADockerHostThatIsNoURL(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}

	proxy := &Proxy{Name: "a", ExternalIP: netip.MustParseAddr("127.0.0.2"), DockerHost: "a b:1"}
	proxy.Start(listener)
	proxy.watching.Wait()
	proxy.Close()
}
