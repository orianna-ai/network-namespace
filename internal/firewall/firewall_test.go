package firewall

import (
	"net/netip"
	"testing"

	"github.com/orianna-ai/network-namespace/internal/api"
)

func TestTarget(t *testing.T) {
	gateway := netip.MustParseAddr("192.168.127.1")
	resolver := netip.MustParseAddr("169.254.20.10")

	route := func(s string) api.Route {
		r, err := api.ParseOutboundRoute(s)
		if err != nil {
			t.Fatal(err)
		}

		return r
	}
	internet, host := route("internet"), route("host")
	https, postgres := route("internet:443"), route("host:15432:5432")
	both := []api.Route{internet, host}

	tests := []struct {
		destination string
		routes      []api.Route
		want        string
	}{
		{"192.168.127.1:5432", []api.Route{host}, "127.0.0.1:5432"},
		{"192.168.127.1:5432", []api.Route{internet}, ""},
		{"192.168.127.1:5432", []api.Route{postgres}, "127.0.0.1:15432"},
		{"192.168.127.1:6379", []api.Route{postgres}, ""},
		{"8.8.8.8:443", []api.Route{internet}, "8.8.8.8:443"},
		{"8.8.8.8:443", []api.Route{host}, ""},
		{"8.8.8.8:443", []api.Route{https}, "8.8.8.8:443"},
		{"8.8.8.8:80", []api.Route{https}, ""},
		{"169.254.20.10:53", []api.Route{https}, "169.254.20.10:53"},
		{"169.254.20.10:53", []api.Route{host}, ""},
		{"169.254.20.10:80", []api.Route{internet}, ""},
		{"169.254.169.254:80", both, ""},
		{"10.0.0.5:5432", both, ""},
		{"172.16.0.1:443", both, ""},
		{"100.64.0.1:443", both, ""},
		{"127.0.0.1:80", both, ""},
	}

	for _, test := range tests {
		policy := Policy{Routes: test.routes, Gateway: gateway, Resolvers: []netip.Addr{resolver}}

		got, err := policy.Target(netip.MustParseAddrPort(test.destination))
		if (err == nil) != (test.want != "") || (err == nil && got.String() != test.want) {
			t.Errorf(
				"Target(%s) with %v = %v, %v; want %q",
				test.destination,
				test.routes,
				got,
				err,
				test.want,
			)
		}
	}
}
