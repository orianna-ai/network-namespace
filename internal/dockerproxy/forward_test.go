//go:build linux

package dockerproxy

import (
	"net/netip"
	"slices"
	"testing"
	"time"
)

// TestStartSyncs checks that a proxy forwards the TCP ports of the namespace's running containers
// when it starts, and closes the forwards of containers that stopped.
func TestStartSyncs(t *testing.T) {
	proxy, _, outbound := newProxy(t)
	outbound.ports[9000] = fakeForward{Port: 9000, Owner: "stopped"}
	outbound.ports[8080] = fakeForward{Port: 8080, Owner: "mine"}

	startProxy(t, proxy)

	want := []fakeForward{
		{Port: 8080, Target: netip.MustParseAddrPort("127.0.0.2:8080"), Owner: "mine"},
	}
	synced := func() bool { return slices.Equal(outbound.forwards(), want) }

	if !eventually(synced, 5*time.Second) {
		t.Errorf("got forwards %v, want %v", outbound.forwards(), want)
	}
}
