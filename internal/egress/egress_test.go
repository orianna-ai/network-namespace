package egress

import (
	"net/netip"
	"testing"
)

func TestTarget(t *testing.T) {
	gateway := netip.MustParseAddr("192.168.127.1")
	resolver := netip.MustParseAddr("169.254.20.10")

	tests := []struct {
		destination string
		policy      Policy
		want        string
	}{
		{"192.168.127.1:5432", Policy{Host: true}, "127.0.0.1:5432"},
		{"192.168.127.1:5432", Policy{Internet: true}, ""},
		{"8.8.8.8:443", Policy{Internet: true}, "8.8.8.8:443"},
		{"8.8.8.8:443", Policy{Host: true}, ""},
		{"169.254.20.10:53", Policy{Internet: true}, "169.254.20.10:53"},
		{"169.254.20.10:53", Policy{Host: true}, ""},
		{"169.254.20.10:80", Policy{Internet: true}, ""},
		{"169.254.169.254:80", Policy{Internet: true, Host: true}, ""},
		{"10.0.0.5:5432", Policy{Internet: true, Host: true}, ""},
		{"172.16.0.1:443", Policy{Internet: true, Host: true}, ""},
		{"100.64.0.1:443", Policy{Internet: true, Host: true}, ""},
		{"127.0.0.1:80", Policy{Internet: true, Host: true}, ""},
	}

	for _, test := range tests {
		test.policy.Gateway, test.policy.Resolvers = gateway, []netip.Addr{resolver}

		got, err := test.policy.Target(netip.MustParseAddrPort(test.destination))
		if (err == nil) != (test.want != "") || (err == nil && got.String() != test.want) {
			t.Errorf("%+v.Target(%s) = %v, %v; want %q", test.policy, test.destination, got, err, test.want)
		}
	}
}
