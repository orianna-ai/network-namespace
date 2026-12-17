//go:build linux

package firewall

import (
	"cmp"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/orianna-ai/network-namespace/internal/api"
)

// TestTarget checks where Target sends a connection to each kind of destination, or that it
// refuses it, with the routes each case gives. TestDefaultBlockedCIDRs covers the ranges a route to
// the internet blocks by default.
func TestTarget(t *testing.T) {
	tests := []struct {
		name             string
		routes           []string
		loopbackResolver bool
		network          string
		destination      string
		want             string
	}{
		{
			name:        "host via gateway",
			routes:      []string{"to-host"},
			destination: "192.168.127.1:5432",
			want:        "127.0.0.1:5432",
		},
		{
			name:        "host via fallback",
			routes:      []string{"to-host"},
			destination: "192.168.127.3:5432",
			want:        "127.0.0.1:5432",
		},
		{
			name:        "host without a route",
			routes:      []string{"to-internet"},
			destination: "192.168.127.1:5432",
			want:        "",
		},
		{
			name:        "host port mapped",
			routes:      []string{"to-host --internal-port 5432 --external-port 15432"},
			destination: "192.168.127.1:5432",
			want:        "127.0.0.1:15432",
		},
		{
			name: "host port mapped, before a route for every port",
			routes: []string{
				"to-host",
				"to-host --internal-port 5432 --external-port 15432",
			},
			destination: "192.168.127.1:5432",
			want:        "127.0.0.1:15432",
		},
		{
			name: "another host port, with a route for every port",
			routes: []string{
				"to-host",
				"to-host --internal-port 5432 --external-port 15432",
			},
			destination: "192.168.127.1:6379",
			want:        "127.0.0.1:6379",
		},
		{
			name:        "host port not routed",
			routes:      []string{"to-host --internal-port 5432 --external-port 15432"},
			destination: "192.168.127.1:6379",
			want:        "",
		},
		{
			name:        "another namespace's port via gateway",
			routes:      []string{"to-host"},
			destination: "192.168.127.1:6380",
			want:        "",
		},
		{
			name:        "another namespace's port via fallback",
			routes:      []string{"to-host"},
			destination: "192.168.127.3:6380",
			want:        "",
		},
		{
			name:        "another namespace's port, named",
			routes:      []string{"to-host --internal-port 6380"},
			destination: "192.168.127.1:6380",
			want:        "",
		},
		{
			name:        "another namespace's port, mapped to",
			routes:      []string{"to-host --internal-port 5432 --external-port 6380"},
			destination: "192.168.127.1:5432",
			want:        "",
		},
		{
			name:        "maybe another namespace's port",
			routes:      []string{"to-host"},
			destination: "192.168.127.1:6390",
			want:        "",
		},
		{
			name:        "UDP on another namespace's TCP port",
			routes:      []string{"to-host"},
			network:     "udp",
			destination: "192.168.127.1:6380",
			want:        "127.0.0.1:6380",
		},
		{
			name:        "UDP where it can't tell whether a TCP port is another namespace's",
			routes:      []string{"to-host"},
			network:     "udp",
			destination: "192.168.127.3:6390",
			want:        "127.0.0.1:6390",
		},
		{
			name:        "internet",
			routes:      []string{"to-internet"},
			destination: "8.8.8.8:443",
			want:        "8.8.8.8:443",
		},
		{
			name:        "internet without a route",
			routes:      []string{"to-host"},
			destination: "8.8.8.8:443",
			want:        "",
		},
		{
			name:        "internet port routed",
			routes:      []string{"to-internet --external-port 443"},
			destination: "8.8.8.8:443",
			want:        "8.8.8.8:443",
		},
		{
			name:        "internet port not routed",
			routes:      []string{"to-internet --external-port 443"},
			destination: "8.8.8.8:80",
			want:        "",
		},
		{
			name:        "internet range blocked",
			routes:      []string{"to-internet --blocked-cidr 34.118.224.0/20"},
			destination: "34.118.224.1:443",
			want:        "",
		},
		{
			name: "internet address blocked",
			routes: []string{
				"to-internet --blocked-cidr 8.8.4.4 --blocked-cidr 34.118.224.0/20",
			},
			destination: "8.8.4.4:53",
			want:        "",
		},
		{
			name:        "internet outside the blocked range",
			routes:      []string{"to-internet --blocked-cidr 34.118.224.0/20"},
			destination: "34.118.240.1:443",
			want:        "34.118.240.1:443",
		},
		{
			name: "internet blocked on every port, reached by a route for one port",
			routes: []string{
				"to-internet --blocked-cidr 34.118.224.0/20",
				"to-internet --external-port 443",
			},
			destination: "34.118.224.1:443",
			want:        "34.118.224.1:443",
		},
		{
			name:        "resolver on any internet port",
			routes:      []string{"to-internet --external-port 443"},
			destination: "169.254.20.10:53",
			want:        "169.254.20.10:53",
		},
		{
			name:        "resolver needs internet",
			routes:      []string{"to-host"},
			destination: "169.254.20.10:53",
			want:        "",
		},
		{
			name:        "resolver on 53 only",
			routes:      []string{"to-internet"},
			destination: "203.0.113.53:80",
			want:        "",
		},
		{
			name:             "loopback resolver via DNS address",
			routes:           []string{"to-internet --external-port 443"},
			loopbackResolver: true,
			destination:      "192.168.127.4:53",
			want:             "127.0.0.53:53",
		},
		{
			name:             "loopback resolver needs internet",
			routes:           []string{"to-host"},
			loopbackResolver: true,
			destination:      "192.168.127.4:53",
			want:             "",
		},
		{
			name:             "DNS address on 53 only",
			routes:           []string{"to-internet", "to-host"},
			loopbackResolver: true,
			destination:      "192.168.127.4:80",
			want:             "",
		},
		{
			name:        "DNS address without a loopback resolver",
			routes:      []string{"to-internet", "to-host"},
			destination: "192.168.127.4:53",
			want:        "",
		},
		{
			name:        "host address",
			routes:      []string{"to-internet"},
			destination: "198.51.99.2:9998",
			want:        "",
		},
		{
			name:        "maybe the host",
			routes:      []string{"to-internet"},
			destination: "198.51.99.9:443",
			want:        "",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			p := policy(t, test.routes, test.loopbackResolver)

			got, err := p.Target(cmp.Or(test.network, "tcp"),
				netip.MustParseAddrPort(test.destination))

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
			if got, err := p.Target("tcp", destination); err == nil {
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
		{name: "an interface's address", address: "127.0.0.1", want: true},
		{name: "a local route's address", address: "127.0.0.2", want: true},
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

// TestBlockedDomains checks that BlockedDomains lists the names every route to the internet
// blocks, and none from a route to the host.
func TestBlockedDomains(t *testing.T) {
	tests := []struct {
		name   string
		routes []string
		want   []string
	}{
		{name: "no routes", routes: nil, want: nil},
		{
			name:   "a route to the internet",
			routes: []string{"to-internet --blocked-domain a.com --blocked-domain b.com"},
			want:   []string{"a.com", "b.com"},
		},
		{name: "a route to the host", routes: []string{"to-host"}, want: nil},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			p := policy(t, test.routes, false)

			if got := p.BlockedDomains(); !slices.Equal(got, test.want) {
				t.Errorf("BlockedDomains() = %v, want %v", got, test.want)
			}
		})
	}
}

// TestBlockedDomainsNormalized checks that BlockedDomains lists the names a route to the internet
// blocks as names are compared, however the route was given them, so each still blocks its name.
func TestBlockedDomainsNormalized(t *testing.T) {
	tests := []struct {
		name   string
		domain string
	}{
		{name: "in upper case", domain: "Example.COM"},
		{name: "with a trailing dot", domain: "example.com."},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			internet := &api.ToInternet{BlockedDomains: []string{test.domain}}
			p := &Policy{Routes: []api.Route{{ToInternet: internet}}}

			if got := p.BlockedDomains(); !slices.Equal(got, []string{"example.com"}) {
				t.Errorf("BlockedDomains() = %q, want [example.com]", got)
			}
		})
	}
}

// TestReadResolvers checks that ReadResolvers lists the nameservers in a resolv.conf, loopback
// ones included and IPv4-mapped ones as IPv4, and skips lines it can't read.
func TestReadResolvers(t *testing.T) {
	path := t.TempDir() + "/resolv.conf"

	conf := "# systemd-resolved\nnameserver 127.0.0.53\nnameserver ::ffff:10.0.0.2\n" +
		"nameserver bad\noptions edns0\n"
	if err := os.WriteFile(path, []byte(conf), 0o600); err != nil {
		t.Fatal(err)
	}

	want := addresses("127.0.0.53", "10.0.0.2")
	if got := ReadResolvers(path); !slices.Equal(got, want) {
		t.Errorf("ReadResolvers = %v, want %v", got, want)
	}
}

// policy is the policy of a namespace on 192.168.127.0/24 with `routes` out of it, whose host has
// the addresses 127.0.0.1 and 198.51.99.2, can't tell whether 198.51.99.9 is its, where another
// namespace forwards port 6380 and it can't tell whether one forwards 6390, and has the
// resolvers 169.254.20.10 and either 203.0.113.53 or, with `loopbackResolver`, 127.0.0.53.
func policy(t *testing.T, routes []string, loopbackResolver bool) *Policy {
	t.Helper()

	resolvers := addresses("169.254.20.10", "203.0.113.53")
	if loopbackResolver {
		resolvers = addresses("127.0.0.53", "169.254.20.10")
	}

	host := addresses("127.0.0.1", "198.51.99.2")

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
		IsForwarded: func(port uint16) (bool, error) {
			if port == 6390 {
				return false, errors.New("unreadable")
			}

			return port == 6380, nil
		},
	}

	var spec api.NamespaceSpec

	for i, s := range routes {
		if err := spec.AddRoute(fmt.Sprintf("route-%d", i), parseRoute(t, s)); err != nil {
			t.Fatal(err)
		}
	}

	for _, name := range spec.RouteNames() {
		p.Routes = append(p.Routes, realized(spec.Routes[name]))
	}

	return p
}

// realized is `route` as the namespace runs it.
func realized(route api.Route) api.Route {
	if route.ToInternet != nil {
		internet := route.ToInternet.Realized()
		route.ToInternet = &internet
	}

	return route
}

// parseRoute parses `s`, a route as route takes it: its kind, then each field as --name VALUE. It
// fails the test if it can't.
func parseRoute(t *testing.T, s string) api.Route {
	t.Helper()

	words := strings.Fields(s)

	route, err := api.NewRoute(words[0])
	if err != nil {
		t.Fatal(err)
	}

	for i := 1; i+1 < len(words); i += 2 {
		if err := route.Set(strings.TrimPrefix(words[i], "--"), words[i+1]); err != nil {
			t.Fatal(err)
		}
	}

	return route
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

	defaults := realized(api.Route{ToInternet: &api.ToInternet{}})
	withoutTen := internet(slices.DeleteFunc(
		slices.Clone(defaults.ToInternet.BlockedCIDRs),
		func(cidr string) bool { return cidr == "10.0.0.0/8" },
	)...)

	tests := []struct {
		name        string
		route       api.Route
		destination string
		want        string
	}{
		{name: "the metadata server", route: defaults, destination: "169.254.169.254:80", want: ""},
		{name: "a private address", route: defaults, destination: "10.1.2.3:443", want: ""},
		{
			name:        "the shared address space",
			route:       defaults,
			destination: "100.64.0.1:443",
			want:        "",
		},
		{name: "loopback", route: defaults, destination: "127.0.0.1:80", want: ""},
		{name: "this network", route: defaults, destination: "0.1.2.3:443", want: ""},
		{name: "documentation", route: defaults, destination: "192.0.2.2:443", want: ""},
		{name: "benchmarking", route: defaults, destination: "198.19.255.255:443", want: ""},
		{name: "reserved", route: defaults, destination: "240.0.0.1:443", want: ""},
		{
			name:        "a public address",
			route:       defaults,
			destination: "8.8.8.8:443",
			want:        "8.8.8.8:443",
		},
		{
			name:        "a removed default",
			route:       withoutTen,
			destination: "10.1.2.3:443",
			want:        "10.1.2.3:443",
		},
		{
			name:        "another default still blocked",
			route:       withoutTen,
			destination: "172.16.0.1:443",
			want:        "",
		},
		{
			name:        "no blocks: private",
			route:       internet(),
			destination: "10.1.2.3:443",
			want:        "10.1.2.3:443",
		},
		{
			name:        "no blocks: the metadata server",
			route:       internet(),
			destination: "169.254.169.254:80",
			want:        "169.254.169.254:80",
		},
		{
			name:        "no blocks: public",
			route:       internet(),
			destination: "8.8.8.8:443",
			want:        "8.8.8.8:443",
		},
		{
			name:        "no blocks: the host's own address",
			route:       internet(),
			destination: "198.51.99.2:443",
			want:        "",
		},
		{
			name:        "a resolver in a blocked range, on 53",
			route:       defaults,
			destination: "169.254.20.10:53",
			want:        "169.254.20.10:53",
		},
		{
			name:        "a resolver in a blocked range, on 80",
			route:       defaults,
			destination: "169.254.20.10:80",
			want:        "",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			p := policy(t, nil, false)
			p.Routes = []api.Route{test.route}

			got := ""

			destination := netip.MustParseAddrPort(test.destination)
			if target, err := p.Target("tcp", destination); err == nil {
				got = target.String()
			}

			if got != test.want {
				t.Errorf("Target(%s) = %q, want %q", test.destination, got, test.want)
			}
		})
	}
}
