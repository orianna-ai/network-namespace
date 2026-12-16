package firewall

import (
	"net/netip"
	"os"
	"slices"
	"testing"

	"github.com/orianna-ai/network-namespace/internal/api"
)

func TestTarget(t *testing.T) {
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

	addresses := func(s ...string) []netip.Addr {
		var result []netip.Addr
		for _, a := range s {
			result = append(result, netip.MustParseAddr(a))
		}

		return result
	}
	resolvers := addresses("169.254.20.10", "203.0.113.53")
	loopbackResolvers := addresses("127.0.0.53", "169.254.20.10")

	tests := []struct {
		destination string
		routes      []api.Route
		resolvers   []netip.Addr
		want        string
	}{
		{"192.168.127.1:5432", []api.Route{host}, resolvers, "127.0.0.1:5432"},
		{"192.168.127.1:5432", []api.Route{internet}, resolvers, ""},
		{"192.168.127.1:5432", []api.Route{postgres}, resolvers, "127.0.0.1:15432"},
		{"192.168.127.1:6379", []api.Route{postgres}, resolvers, ""},
		{"192.168.127.3:5432", []api.Route{host}, resolvers, "127.0.0.1:5432"},
		{"8.8.8.8:443", []api.Route{internet}, resolvers, "8.8.8.8:443"},
		{"8.8.8.8:443", []api.Route{host}, resolvers, ""},
		{"8.8.8.8:443", []api.Route{https}, resolvers, "8.8.8.8:443"},
		{"8.8.8.8:80", []api.Route{https}, resolvers, ""},

		// The host's resolvers, wherever they are, on port 53 only.
		{"169.254.20.10:53", []api.Route{https}, resolvers, "169.254.20.10:53"},
		{"203.0.113.53:53", []api.Route{internet}, resolvers, "203.0.113.53:53"},
		{"169.254.20.10:53", []api.Route{host}, resolvers, ""},
		{"169.254.20.10:80", []api.Route{internet}, resolvers, ""},
		{"203.0.113.53:80", []api.Route{internet}, resolvers, ""},

		// A resolver on the host's loopback is reached through the DNS address only.
		{"192.168.127.4:53", []api.Route{https}, loopbackResolvers, "127.0.0.53:53"},
		{"192.168.127.4:53", []api.Route{host}, loopbackResolvers, ""},
		{"192.168.127.4:80", both, loopbackResolvers, ""},
		{"192.168.127.4:53", both, resolvers, ""},
		{"127.0.0.53:53", both, loopbackResolvers, ""},
		{"169.254.20.10:53", []api.Route{internet}, loopbackResolvers, "169.254.20.10:53"},

		// The host's own addresses, but through the gateway.
		{"198.51.99.2:9998", []api.Route{internet}, resolvers, ""},
		{"[2600::2]:443", []api.Route{internet}, resolvers, ""},
		{"[2002:c633:6302::1]:443", []api.Route{internet}, resolvers, ""},
		{"[64:ff9b::c633:6302]:443", []api.Route{internet}, resolvers, ""},

		// Private, link-local, loopback and special-purpose addresses.
		{"169.254.169.254:80", both, resolvers, ""},
		{"10.0.0.5:5432", both, resolvers, ""},
		{"172.16.0.1:443", both, resolvers, ""},
		{"100.64.0.1:443", both, resolvers, ""},
		{"127.0.0.1:80", both, resolvers, ""},
		{"0.1.2.3:443", both, resolvers, ""},
		{"192.0.0.9:443", both, resolvers, ""},
		{"192.0.2.2:443", both, resolvers, ""},
		{"198.18.0.1:443", both, resolvers, ""},
		{"198.19.255.255:443", both, resolvers, ""},
		{"198.51.100.1:443", both, resolvers, ""},
		{"203.0.113.1:443", both, resolvers, ""},
		{"240.0.0.1:443", both, resolvers, ""},
		{"[2001:db8::1]:443", both, resolvers, ""},
		{"[100::1]:443", both, resolvers, ""},
		{"[2001:2::1]:443", both, resolvers, ""},
		{"[::ffff:10.0.0.5]:443", both, resolvers, ""},
		{"[::ffff:8.8.8.8]:443", []api.Route{internet}, resolvers, "[::ffff:8.8.8.8]:443"},
		{"[fd00::1]:443", both, resolvers, ""},
		{"[64:ff9b::a00:5]:443", both, resolvers, ""},
		{"[64:ff9b::c000:202]:443", both, resolvers, ""},
		{"[2002:a00:5::1]:443", both, resolvers, ""},
		{"[2002:cb00:7101::1]:443", both, resolvers, ""},

		// Public addresses, IPv4 ones carried in IPv6 included.
		{"[2606:4700::1111]:443", []api.Route{internet}, resolvers, "[2606:4700::1111]:443"},
		{"[64:ff9b::808:808]:443", []api.Route{internet}, resolvers, "[64:ff9b::808:808]:443"},
		{"[2002:808:808::1]:443", []api.Route{internet}, resolvers, "[2002:808:808::1]:443"},
		{"[::ffff:8.8.8.8]:443", []api.Route{internet}, resolvers, "[::ffff:8.8.8.8]:443"},
	}

	for _, test := range tests {
		policy := Policy{
			Routes:        test.routes,
			Gateway:       netip.MustParseAddr("192.168.127.1"),
			Localhost:     netip.MustParseAddr("192.168.127.3"),
			DNS:           netip.MustParseAddr("192.168.127.4"),
			Resolvers:     test.resolvers,
			HostAddresses: addresses("127.0.0.1", "198.51.99.2", "2600::2", "::1"),
		}

		got, err := policy.Target(netip.MustParseAddrPort(test.destination))
		if (err == nil) != (test.want != "") || (err == nil && got.String() != test.want) {
			t.Errorf(
				"Target(%s) with %v and resolvers %v = %v, %v; want %q",
				test.destination,
				test.routes,
				test.resolvers,
				got,
				err,
				test.want,
			)
		}
	}
}

func TestResolvers(t *testing.T) {
	path := t.TempDir() + "/resolv.conf"

	conf := "# systemd-resolved\nnameserver 127.0.0.53\nnameserver ::ffff:10.0.0.2\n" +
		"nameserver bad\noptions edns0\n"
	if err := os.WriteFile(path, []byte(conf), 0o600); err != nil {
		t.Fatal(err)
	}

	got := Resolvers(path)

	want := []netip.Addr{netip.MustParseAddr("127.0.0.53"), netip.MustParseAddr("10.0.0.2")}
	if !slices.Equal(got, want) {
		t.Errorf("Resolvers = %v, want %v", got, want)
	}
}
