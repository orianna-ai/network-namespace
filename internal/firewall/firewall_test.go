package firewall

import (
	"net/netip"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/orianna-ai/network-namespace/internal/api"
)

func TestTarget(t *testing.T) {
	tests := []struct {
		name             string
		routes           string
		loopbackResolver bool
		destination      string
		want             string
	}{
		{"host via gateway", "host", false, "192.168.127.1:5432", "127.0.0.1:5432"},
		{"host via fallback", "host", false, "192.168.127.3:5432", "127.0.0.1:5432"},
		{"host without a route", "internet", false, "192.168.127.1:5432", ""},
		{"host port mapped", "host:15432:5432", false, "192.168.127.1:5432", "127.0.0.1:15432"},
		{"host port not routed", "host:15432:5432", false, "192.168.127.1:6379", ""},
		{"internet", "internet", false, "8.8.8.8:443", "8.8.8.8:443"},
		{"internet without a route", "host", false, "8.8.8.8:443", ""},
		{"internet port routed", "internet:443", false, "8.8.8.8:443", "8.8.8.8:443"},
		{"internet port not routed", "internet:443", false, "8.8.8.8:80", ""},
		{
			"resolver on any internet port",
			"internet:443",
			false,
			"169.254.20.10:53",
			"169.254.20.10:53",
		},
		{"resolver needs internet", "host", false, "169.254.20.10:53", ""},
		{"resolver on 53 only", "internet", false, "203.0.113.53:80", ""},
		{
			"loopback resolver via DNS address",
			"internet:443",
			true,
			"192.168.127.4:53",
			"127.0.0.53:53",
		},
		{"loopback resolver needs internet", "host", true, "192.168.127.4:53", ""},
		{"DNS address on 53 only", "internet host", true, "192.168.127.4:80", ""},
		{"DNS address without a loopback resolver", "internet host", false, "192.168.127.4:53", ""},
		{"loopback resolver at its own address", "internet host", true, "127.0.0.53:53", ""},
		{"host address", "internet", false, "198.51.99.2:9998", ""},
		{"host IPv6 address", "internet", false, "[2600::2]:443", ""},
		{"host address in 6to4", "internet", false, "[2002:c633:6302::1]:443", ""},
		{"host address in NAT64", "internet", false, "[64:ff9b::c633:6302]:443", ""},
		{"metadata server", "internet host", false, "169.254.169.254:80", ""},
		{"private", "internet host", false, "10.0.0.5:5432", ""},
		{"shared address space", "internet host", false, "100.64.0.1:443", ""},
		{"loopback", "internet host", false, "127.0.0.1:80", ""},
		{"this network", "internet host", false, "0.1.2.3:443", ""},
		{"documentation", "internet host", false, "192.0.2.2:443", ""},
		{"benchmarking", "internet host", false, "198.19.255.255:443", ""},
		{"reserved", "internet host", false, "240.0.0.1:443", ""},
		{"unique local", "internet host", false, "[fd00::1]:443", ""},
		{"IPv6 documentation", "internet host", false, "[2001:db8::1]:443", ""},
		{"IPv6 discard", "internet host", false, "[100::1]:443", ""},
		{"private, IPv4-mapped", "internet host", false, "[::ffff:10.0.0.5]:443", ""},
		{"private in NAT64", "internet host", false, "[64:ff9b::a00:5]:443", ""},
		{"private in 6to4", "internet host", false, "[2002:a00:5::1]:443", ""},
		{"public IPv6", "internet", false, "[2606:4700::1111]:443", "[2606:4700::1111]:443"},
		{"public in NAT64", "internet", false, "[64:ff9b::808:808]:443", "[64:ff9b::808:808]:443"},
		{"public in 6to4", "internet", false, "[2002:808:808::1]:443", "[2002:808:808::1]:443"},
		{"public, IPv4-mapped", "internet", false, "[::ffff:8.8.8.8]:443", "[::ffff:8.8.8.8]:443"},
	}

	for _, test := range tests {
		p := policy(t, strings.Fields(test.routes), test.loopbackResolver)

		got, err := p.Target(netip.MustParseAddrPort(test.destination))

		if (err == nil) != (test.want != "") || (err == nil && got.String() != test.want) {
			t.Errorf(
				"%s: Target(%s) = %v, %v; want %q",
				test.name,
				test.destination,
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

	want := addresses("127.0.0.53", "10.0.0.2")
	if got := Resolvers(path); !slices.Equal(got, want) {
		t.Errorf("Resolvers = %v, want %v", got, want)
	}
}

// policy is the policy of a namespace on 192.168.127.0/24 with `routes` out of it, whose host has
// the addresses 127.0.0.1, 198.51.99.2, 2600::2 and ::1, and the resolvers 169.254.20.10 and
// either 203.0.113.53 or, with `loopbackResolver`, 127.0.0.53.
func policy(t *testing.T, routes []string, loopbackResolver bool) Policy {
	t.Helper()

	resolvers := addresses("169.254.20.10", "203.0.113.53")
	if loopbackResolver {
		resolvers = addresses("127.0.0.53", "169.254.20.10")
	}

	p := Policy{
		Gateway:       netip.MustParseAddr("192.168.127.1"),
		Localhost:     netip.MustParseAddr("192.168.127.3"),
		DNS:           netip.MustParseAddr("192.168.127.4"),
		Resolvers:     resolvers,
		HostAddresses: addresses("127.0.0.1", "198.51.99.2", "2600::2", "::1"),
	}

	for _, s := range routes {
		route, err := api.ParseOutboundRoute(s)
		if err != nil {
			t.Fatal(err)
		}

		p.Routes = append(p.Routes, route)
	}

	return p
}

// addresses parses each of `s` as an IP address.
func addresses(s ...string) []netip.Addr {
	var result []netip.Addr
	for _, a := range s {
		result = append(result, netip.MustParseAddr(a))
	}

	return result
}
