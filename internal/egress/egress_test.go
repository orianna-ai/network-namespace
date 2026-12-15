package egress

import (
	"net/netip"
	"testing"

	"github.com/orianna-ai/network-namespace/internal/api"
)

func TestTarget(t *testing.T) {
	gateway := netip.MustParseAddr("192.168.127.1")
	resolver := netip.MustParseAddr("169.254.20.10")

	internet := api.EgressRule{To: []api.Peer{{Internet: &api.InternetPeer{}}}}
	host := api.EgressRule{To: []api.Peer{{Host: &api.HostPeer{}}}}
	both := api.EgressRule{To: append(internet.To, host.To...)}
	https := api.EgressRule{To: internet.To, Ports: []api.Port{{InternalPort: 443}}}
	postgres := api.EgressRule{To: host.To, Ports: []api.Port{{InternalPort: 5432, ExternalPort: 15432}}}

	tests := []struct {
		destination string
		rules       []api.EgressRule
		want        string
	}{
		{"192.168.127.1:5432", []api.EgressRule{host}, "127.0.0.1:5432"},
		{"192.168.127.1:5432", []api.EgressRule{internet}, ""},
		{"192.168.127.1:5432", []api.EgressRule{postgres}, "127.0.0.1:15432"},
		{"192.168.127.1:6379", []api.EgressRule{postgres}, ""},
		{"8.8.8.8:443", []api.EgressRule{internet}, "8.8.8.8:443"},
		{"8.8.8.8:443", []api.EgressRule{host}, ""},
		{"8.8.8.8:443", []api.EgressRule{https}, "8.8.8.8:443"},
		{"8.8.8.8:80", []api.EgressRule{https}, ""},
		{"169.254.20.10:53", []api.EgressRule{https}, "169.254.20.10:53"},
		{"169.254.20.10:53", []api.EgressRule{host}, ""},
		{"169.254.20.10:80", []api.EgressRule{internet}, ""},
		{"169.254.169.254:80", []api.EgressRule{both}, ""},
		{"10.0.0.5:5432", []api.EgressRule{both}, ""},
		{"172.16.0.1:443", []api.EgressRule{both}, ""},
		{"100.64.0.1:443", []api.EgressRule{both}, ""},
		{"127.0.0.1:80", []api.EgressRule{both}, ""},
	}

	for _, test := range tests {
		policy := Policy{Rules: test.rules, Gateway: gateway, Resolvers: []netip.Addr{resolver}}

		got, err := policy.Target(netip.MustParseAddrPort(test.destination))
		if (err == nil) != (test.want != "") || (err == nil && got.String() != test.want) {
			t.Errorf("Target(%s) with %+v = %v, %v; want %q", test.destination, test.rules, got, err, test.want)
		}
	}
}
