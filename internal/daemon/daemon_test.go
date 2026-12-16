//go:build linux

package daemon

import (
	"net/netip"
	"os"
	"slices"
	"testing"

	"github.com/orianna-ai/network-namespace/internal/netns"
	"github.com/orianna-ai/network-namespace/internal/sockdiag"
)

// TestMain runs the test binary as the namespace's helper when netns starts it as one.
func TestMain(m *testing.M) {
	if len(os.Args) == 3 && os.Args[1] == netns.HelperCommand {
		os.Exit(netns.RunHelper(os.Args[2]))
	}

	os.Exit(m.Run())
}

// TestListeningPorts checks which ports status.listening_ports shows: every port listening inside,
// those forwarded to the namespace's containers too, but not the Docker API's.
func TestListeningPorts(t *testing.T) {
	loopback := netip.MustParseAddr("127.0.0.1")
	listeners := []sockdiag.Listener{
		{Address: loopback, Port: 3000},
		{Address: netip.IPv6Unspecified(), Port: 3000},
		{Address: loopback, Port: 5432},
		{Address: loopback, Port: 2375},
	}

	tests := []struct {
		name       string
		dockerPort uint16
		want       []uint16
	}{
		{name: "no-route-to-docker", dockerPort: 0, want: []uint16{2375, 3000, 5432}},
		{name: "route-to-docker", dockerPort: 2375, want: []uint16{3000, 5432}},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := listeningPorts(listeners, test.dockerPort); !slices.Equal(got, test.want) {
				t.Errorf("listeningPorts = %v, want %v", got, test.want)
			}
		})
	}
}
