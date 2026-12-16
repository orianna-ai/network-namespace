//go:build linux

package firewall

import (
	"errors"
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
		routes           []string
		loopbackResolver bool
		destination      string
		want             string
	}{
		{"host via gateway", []string{"to-host"}, false, "192.168.127.1:5432", "127.0.0.1:5432"},
		{"host via fallback", []string{"to-host"}, false, "192.168.127.3:5432", "127.0.0.1:5432"},
		{"host without a route", []string{"to-internet"}, false, "192.168.127.1:5432", ""},
		{
			"host port mapped",
			[]string{"to-host --internal-port 5432 --external-port 15432"},
			false,
			"192.168.127.1:5432",
			"127.0.0.1:15432",
		},
		{
			"host port not routed",
			[]string{"to-host --internal-port 5432 --external-port 15432"},
			false,
			"192.168.127.1:6379",
			"",
		},
		{"internet", []string{"to-internet"}, false, "8.8.8.8:443", "8.8.8.8:443"},
		{"internet without a route", []string{"to-host"}, false, "8.8.8.8:443", ""},
		{
			"internet port routed",
			[]string{"to-internet --external-port 443"},
			false,
			"8.8.8.8:443",
			"8.8.8.8:443",
		},
		{
			"internet port not routed",
			[]string{"to-internet --external-port 443"},
			false,
			"8.8.8.8:80",
			"",
		},
		{
			"internet range blocked",
			[]string{"to-internet --blocked-cidr 34.118.224.0/20"},
			false,
			"34.118.224.1:443",
			"",
		},
		{
			"internet address blocked",
			[]string{"to-internet --blocked-cidr 8.8.4.4 --blocked-cidr 34.118.224.0/20"},
			false,
			"8.8.4.4:53",
			"",
		},
		{
			"internet outside the blocked range",
			[]string{"to-internet --blocked-cidr 34.118.224.0/20"},
			false,
			"34.118.240.1:443",
			"34.118.240.1:443",
		},
		{
			"internet blocked on every port, reached by a route for one port",
			[]string{
				"to-internet --blocked-cidr 34.118.224.0/20",
				"to-internet --external-port 443",
			},
			false,
			"34.118.224.1:443",
			"34.118.224.1:443",
		},
		{
			"resolver on any internet port",
			[]string{"to-internet --external-port 443"},
			false,
			"169.254.20.10:53",
			"169.254.20.10:53",
		},
		{"resolver needs internet", []string{"to-host"}, false, "169.254.20.10:53", ""},
		{"resolver on 53 only", []string{"to-internet"}, false, "203.0.113.53:80", ""},
		{
			"loopback resolver via DNS address",
			[]string{"to-internet --external-port 443"},
			true,
			"192.168.127.4:53",
			"127.0.0.53:53",
		},
		{"loopback resolver needs internet", []string{"to-host"}, true, "192.168.127.4:53", ""},
		{
			"DNS address on 53 only",
			[]string{"to-internet", "to-host"},
			true,
			"192.168.127.4:80",
			"",
		},
		{
			"DNS address without a loopback resolver",
			[]string{"to-internet", "to-host"},
			false,
			"192.168.127.4:53",
			"",
		},
		{
			"loopback resolver at its own address",
			[]string{"to-internet", "to-host"},
			true,
			"127.0.0.53:53",
			"",
		},
		{"host address", []string{"to-internet"}, false, "198.51.99.2:9998", ""},
		{"maybe the host", []string{"to-internet"}, false, "198.51.99.9:443", ""},
		{"host IPv6 address", []string{"to-internet"}, false, "[2600::2]:443", ""},
		{"host address in 6to4", []string{"to-internet"}, false, "[2002:c633:6302::1]:443", ""},
		{"host address in NAT64", []string{"to-internet"}, false, "[64:ff9b::c633:6302]:443", ""},
		{"metadata server", []string{"to-internet", "to-host"}, false, "169.254.169.254:80", ""},
		{"private", []string{"to-internet", "to-host"}, false, "10.0.0.5:5432", ""},
		{"shared address space", []string{"to-internet", "to-host"}, false, "100.64.0.1:443", ""},
		{"loopback", []string{"to-internet", "to-host"}, false, "127.0.0.1:80", ""},
		{"this network", []string{"to-internet", "to-host"}, false, "0.1.2.3:443", ""},
		{"documentation", []string{"to-internet", "to-host"}, false, "192.0.2.2:443", ""},
		{"benchmarking", []string{"to-internet", "to-host"}, false, "198.19.255.255:443", ""},
		{"reserved", []string{"to-internet", "to-host"}, false, "240.0.0.1:443", ""},
		{"unique local", []string{"to-internet", "to-host"}, false, "[fd00::1]:443", ""},
		{"IPv6 documentation", []string{"to-internet", "to-host"}, false, "[2001:db8::1]:443", ""},
		{"IPv6 discard", []string{"to-internet", "to-host"}, false, "[100::1]:443", ""},
		{
			"private, IPv4-mapped",
			[]string{"to-internet", "to-host"},
			false,
			"[::ffff:10.0.0.5]:443",
			"",
		},
		{"private in NAT64", []string{"to-internet", "to-host"}, false, "[64:ff9b::a00:5]:443", ""},
		{"private in 6to4", []string{"to-internet", "to-host"}, false, "[2002:a00:5::1]:443", ""},
		{
			"public IPv6",
			[]string{"to-internet"},
			false,
			"[2606:4700::1111]:443",
			"[2606:4700::1111]:443",
		},
		{
			"public in NAT64",
			[]string{"to-internet"},
			false,
			"[64:ff9b::808:808]:443",
			"[64:ff9b::808:808]:443",
		},
		{
			"public in 6to4",
			[]string{"to-internet"},
			false,
			"[2002:808:808::1]:443",
			"[2002:808:808::1]:443",
		},
		{
			"public, IPv4-mapped",
			[]string{"to-internet"},
			false,
			"[::ffff:8.8.8.8]:443",
			"[::ffff:8.8.8.8]:443",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			p := policy(t, test.routes, test.loopbackResolver)

			got, err := p.Target(netip.MustParseAddrPort(test.destination))

			if (err == nil) != (test.want != "") || (err == nil && got.String() != test.want) {
				t.Errorf("Target(%s) = %v, %v; want %q", test.destination, got, err, test.want)
			}
		})
	}
}

// TestTargetRefused checks that a policy without IsHost, such as the zero Policy the daemon starts
// with, refuses connections rather than panicking, and that a connection no route to the internet
// reaches is refused without asking IsHost, which costs a netlink round trip.
func TestTargetRefused(t *testing.T) {
	unasked := func(netip.Addr) (bool, error) {
		t.Error("IsHost was asked about a connection no route reaches")
		return false, nil
	}

	tests := []struct {
		name   string
		routes []api.Route
		isHost func(netip.Addr) (bool, error)
	}{
		{name: "the zero policy", routes: nil, isHost: nil},
		{name: "no IsHost", routes: []api.Route{{ToInternet: &api.ToInternet{}}}, isHost: nil},
		{
			name:   "port no route reaches",
			routes: []api.Route{{ToInternet: &api.ToInternet{ExternalPort: 80}}},
			isHost: unasked,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			p := &Policy{Routes: test.routes, IsHost: test.isHost}

			destination := netip.MustParseAddrPort("8.8.8.8:443")
			if got, err := p.Target(destination); err == nil {
				t.Errorf("Target(%s) = %v, want an error", destination, got)
			}
		})
	}
}

// TestIsHost checks that the kernel's own addresses count as the host's, including those of a
// local route that no interface has, such as 127.0.0.2.
func TestIsHost(t *testing.T) {
	tests := []struct {
		name    string
		address string
		want    bool
	}{
		{"an interface's address", "127.0.0.1", true},
		{"a local route's address", "127.0.0.2", true},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got, err := IsHost(netip.MustParseAddr(test.address))
			if err != nil || got != test.want {
				t.Errorf("IsHost(%s) = %v, %v; want %v", test.address, got, err, test.want)
			}
		})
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
// the addresses 127.0.0.1, 198.51.99.2, 2600::2 and ::1, can't tell whether 198.51.99.9 is its,
// and has the resolvers 169.254.20.10 and either 203.0.113.53 or, with `loopbackResolver`,
// 127.0.0.53.
func policy(t *testing.T, routes []string, loopbackResolver bool) *Policy {
	t.Helper()

	resolvers := addresses("169.254.20.10", "203.0.113.53")
	if loopbackResolver {
		resolvers = addresses("127.0.0.53", "169.254.20.10")
	}

	host := addresses("127.0.0.1", "198.51.99.2", "2600::2", "::1")

	p := &Policy{
		Gateway:   netip.MustParseAddr("192.168.127.1"),
		Localhost: netip.MustParseAddr("192.168.127.3"),
		DNS:       netip.MustParseAddr("192.168.127.4"),
		Resolvers: resolvers,
		IsHost: func(address netip.Addr) (bool, error) {
			if address == netip.MustParseAddr("198.51.99.9") {
				return false, errors.New("no route")
			}

			return slices.Contains(host, address), nil
		},
	}

	var spec api.NamespaceSpec

	for _, s := range routes {
		route, err := api.ParseRoute(strings.Fields(s))
		if err != nil {
			t.Fatal(err)
		}

		spec.AddRoute(route)
	}

	p.Routes = spec.Routes

	return p
}

// addresses parses each of `s` as an IP address.
func addresses(s ...string) []netip.Addr {
	result := make([]netip.Addr, 0, len(s))
	for _, a := range s {
		result = append(result, netip.MustParseAddr(a))
	}

	return result
}

// TestDefaultBlockedCIDRs checks that a new route to the internet blocks the ranges that aren't on
// the internet, that removing one, or giving an empty list, reaches it, and that the host's own
// addresses and its resolvers are handled the same whatever is blocked.
func TestDefaultBlockedCIDRs(t *testing.T) {
	internet := func(blocked ...string) api.Route {
		return api.Route{ToInternet: &api.ToInternet{BlockedCIDRs: append([]string{}, blocked...)}}
	}

	var spec api.NamespaceSpec

	spec.AddRoute(api.Route{ToInternet: &api.ToInternet{}})
	defaults := spec.Routes[0]
	withoutTen := defaults.WithoutValues(internet("10.0.0.0/8"))

	tests := []struct {
		name        string
		route       api.Route
		destination string
		want        string
	}{
		{"the metadata server", defaults, "169.254.169.254:80", ""},
		{"a private address", defaults, "10.1.2.3:443", ""},
		{"a private address in a NAT64 one", defaults, "[64:ff9b::a01:203]:443", ""},
		{"a public address", defaults, "8.8.8.8:443", "8.8.8.8:443"},
		{"a removed default", withoutTen, "10.1.2.3:443", "10.1.2.3:443"},
		{"another default still blocked", withoutTen, "172.16.0.1:443", ""},
		{"no blocks: private", internet(), "10.1.2.3:443", "10.1.2.3:443"},
		{"no blocks: the metadata server", internet(), "169.254.169.254:80", "169.254.169.254:80"},
		{"no blocks: public", internet(), "8.8.8.8:443", "8.8.8.8:443"},
		{"no blocks: the host's own address", internet(), "198.51.99.2:443", ""},
		{"a resolver in a blocked range, on 53", defaults, "169.254.20.10:53", "169.254.20.10:53"},
		{"a resolver in a blocked range, on 80", defaults, "169.254.20.10:80", ""},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			p := policy(t, nil, false)
			p.Routes = []api.Route{test.route}

			got := ""
			if target, err := p.Target(netip.MustParseAddrPort(test.destination)); err == nil {
				got = target.String()
			}

			if got != test.want {
				t.Errorf("Target(%s) = %q, want %q", test.destination, got, test.want)
			}
		})
	}
}
