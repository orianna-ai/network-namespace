package api

import (
	"slices"
	"strings"
	"testing"
)

// TestNewRoute checks that NewRoute and Set read each kind's flags, and that String writes the
// route back as route takes it.
func TestNewRoute(t *testing.T) {
	tests := []struct {
		name string
		args string
		want string
	}{
		{"from the host", "from-host --internal-port 3000", "from-host --internal-port 3000"},
		{
			"from a host port and address",
			"from-host --internal-port 3000 --external-ip ::1 --external-port 32001",
			"from-host --external-ip ::1 --external-port 32001 --internal-port 3000",
		},
		{"to the internet", "to-internet", "to-internet"},
		{
			"to an internet port",
			"to-internet --external-port 443",
			"to-internet --external-port 443",
		},
		{
			"to the internet but some ranges",
			"to-internet --blocked-cidr 34.118.224.1/20 --blocked-cidr 2001:db8::1 " +
				"--blocked-cidr 34.118.224.0/20",
			"to-internet --blocked-cidr 2001:db8::1/128 --blocked-cidr 34.118.224.0/20",
		},
		{"a blocked range that isn't one", "to-internet --blocked-cidr 10.0.0.0/33", ""},
		{
			"to the internet but some names",
			"to-internet --blocked-domain Example.COM. --blocked-domain a.example.org",
			"to-internet --blocked-domain a.example.org --blocked-domain example.com",
		},
		{"a blocked name that isn't one", "to-internet --blocked-domain bad!name.test", ""},
		{"to the host", "to-host", "to-host"},
		{
			"to a host port",
			"to-host --external-port 15432 --internal-port 5432",
			"to-host --internal-port 5432 --external-port 15432",
		},
		{"to Docker", "to-docker --external-ip 127.0.0.2", "to-docker --external-ip 127.0.0.2"},
		{"no kind", "", ""},
		{"an unknown kind", "to-everywhere", ""},
		{"a field of another kind", "to-internet --internal-port 3000", ""},
		{"a port that isn't one", "from-host --internal-port http", ""},
		{"a port too big", "from-host --internal-port 65536", ""},
		{"port 0 inside", "to-host --internal-port 0", ""},
		{"port 0 on the host", "from-host --internal-port 3000 --external-port 0", ""},
		{"port 0 on the internet", "to-internet --external-port 0", ""},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got := ""
			if route, err := parseRoute(test.args); err == nil {
				got = route.String()
			}

			if got != test.want {
				t.Errorf("parseRoute(%q) = %q, want %q", test.args, got, test.want)
			}
		})
	}
}

// TestDefaultName checks the name a route added without one gets, from its kind and port inside.
func TestDefaultName(t *testing.T) {
	tests := []struct {
		name  string
		route string
		want  string
	}{
		{name: "from the host", route: "from-host --internal-port 3000", want: "from-host-3000"},
		{name: "from the host on every port", route: "from-host", want: "from-host"},
		{
			name:  "from a host port",
			route: "from-host --external-port 8080 --internal-port 3000",
			want:  "from-host-3000",
		},
		{name: "to the internet", route: "to-internet", want: "to-internet"},
		{
			name:  "to an internet port",
			route: "to-internet --external-port 443",
			want:  "to-internet-443",
		},
		{name: "to a host port", route: "to-host --internal-port 5432", want: "to-host-5432"},
		{name: "to every host port", route: "to-host", want: "to-host"},
		{name: "to Docker", route: "to-docker", want: "to-docker"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := route(t, test.route).DefaultName(); got != test.want {
				t.Errorf("DefaultName() = %q, want %q", got, test.want)
			}
		})
	}
}

// TestToInternetRealized checks that a running route to the internet blocks the defaults and the
// ranges it names, with the allowed ranges cut out, and that realizing it again changes nothing.
func TestToInternetRealized(t *testing.T) {
	tests := []struct {
		name   string
		route  string
		add    []string
		remove []string
	}{
		{name: "nothing named", route: "to-internet"},
		{
			name:   "a whole default range allowed",
			route:  "to-internet --allowed-cidr 10.0.0.0/8",
			remove: []string{"10.0.0.0/8"},
		},
		{
			name:  "part of a default range allowed",
			route: "to-internet --allowed-cidr 10.1.0.0/16",
			add: []string{
				"10.0.0.0/16", "10.2.0.0/15", "10.4.0.0/14", "10.8.0.0/13", "10.16.0.0/12",
				"10.32.0.0/11", "10.64.0.0/10", "10.128.0.0/9",
			},
			remove: []string{"10.0.0.0/8"},
		},
		{name: "an unblocked range allowed", route: "to-internet --allowed-cidr 8.8.8.0/24"},
		{
			name: "blocking and allowing together",
			route: "to-internet --blocked-cidr 34.118.224.0/20 --allowed-cidr 10.0.0.0/8 " +
				"--allowed-cidr 34.118.230.0/24",
			add: []string{
				"34.118.224.0/22", "34.118.228.0/23", "34.118.231.0/24", "34.118.232.0/21",
			},
			remove: []string{"10.0.0.0/8"},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			want := union(test.add, slices.DeleteFunc(slices.Clone(DefaultBlockedCIDRs),
				func(cidr string) bool { return slices.Contains(test.remove, cidr) }))

			realized := route(t, test.route).ToInternet.Realized()
			if got := realized.BlockedCIDRs; !slices.Equal(got, want) {
				t.Errorf("blocked_cidrs = %q, want %q", got, want)
			}

			if again := realized.Realized(); !slices.Equal(again.BlockedCIDRs, want) {
				t.Errorf("realized again, blocked_cidrs = %q, want %q", again.BlockedCIDRs, want)
			}
		})
	}
}

// TestToHostRealized checks that a running route to the host reaches its external port, or its
// internal port if it gives none.
func TestToHostRealized(t *testing.T) {
	tests := []struct {
		name  string
		route string
		want  string
	}{
		{name: "every port", route: "to-host", want: "to-host"},
		{
			name:  "one port",
			route: "to-host --internal-port 5432",
			want:  "to-host --internal-port 5432 --external-port 5432",
		},
		{
			name:  "one port to another",
			route: "to-host --internal-port 5432 --external-port 15432",
			want:  "to-host --internal-port 5432 --external-port 15432",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			realized := route(t, test.route).ToHost.Realized()
			if got := (Route{ToHost: &realized}).String(); got != test.want {
				t.Errorf("Realized() = %q, want %q", got, test.want)
			}
		})
	}
}

// TestToDockerWithDefaults checks that a route to Docker gets the default Docker host and port
// inside only if it gives none.
func TestToDockerWithDefaults(t *testing.T) {
	tests := []struct {
		name  string
		route ToDocker
		want  ToDocker
	}{
		{
			name:  "naming none",
			route: ToDocker{ExternalIP: "127.0.0.2"},
			want: ToDocker{
				ExternalIP:   "127.0.0.2",
				DockerHost:   DefaultDockerHost,
				InternalPort: DefaultDockerInternalPort,
			},
		},
		{
			name:  "naming both",
			route: ToDocker{DockerHost: "tcp://127.0.0.1:1", InternalPort: 2376},
			want:  ToDocker{DockerHost: "tcp://127.0.0.1:1", InternalPort: 2376},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := test.route.WithDefaults(); got != test.want {
				t.Errorf("WithDefaults() = %+v, want %+v", got, test.want)
			}
		})
	}
}

// TestFromHostExternalIP checks that a from_host route's external_ip must be an IP address.
func TestFromHostExternalIP(t *testing.T) {
	tests := []struct {
		name string
		ip   string
		want string
	}{
		{"a name", "localhost", "isn't an IP address"},
		{"a leading zero", "127.0.0.01", "isn't an IP address"},
		{"empty", "", ""},
		{"the IPv4 wildcard", "0.0.0.0", ""},
		{"IPv6 loopback", "::1", ""},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			route := Route{FromHost: &FromHost{ExternalIP: test.ip, InternalPort: 3000}}

			got := ""
			if err := (NamespaceSpec{Routes: map[string]Route{"r": route}}).Validate(); err != nil {
				got = err.Error()
			}

			if (got == "") != (test.want == "") || !strings.Contains(got, test.want) {
				t.Errorf("external_ip %q: %q, want an error with %q", test.ip, got, test.want)
			}
		})
	}
}

// TestFromHostEveryPort checks that a from_host route with no internal_port forwards every port,
// and takes no external_port, as it picks one for each.
func TestFromHostEveryPort(t *testing.T) {
	tests := []struct {
		name  string
		route FromHost
		want  string
	}{
		{name: "every port", route: FromHost{}},
		{name: "every port on an address", route: FromHost{ExternalIP: "0.0.0.0"}},
		{
			name:  "every port from one host port",
			route: FromHost{ExternalPort: 8080},
			want:  "--external-port needs --internal-port",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			route := Route{FromHost: &test.route}

			got := ""
			if err := (NamespaceSpec{Routes: map[string]Route{"r": route}}).Validate(); err != nil {
				got = err.Error()
			}

			if (got == "") != (test.want == "") || !strings.Contains(got, test.want) {
				t.Errorf("%s: %q, want an error with %q", route, got, test.want)
			}

			if !route.FromHost.EveryPort() {
				t.Errorf("EveryPort() = false, want true")
			}
		})
	}
}

// TestDockerExternalIP checks that a to_docker route's external_ip must be an IPv4 loopback
// address other than 127.0.0.1, or empty to pick one.
func TestDockerExternalIP(t *testing.T) {
	tests := []struct {
		name  string
		ip    string
		valid bool
	}{
		{"a loopback address", "127.0.0.2", true},
		{"another loopback address", "127.1.2.3", true},
		{"the host's loopback address", "127.0.0.1", false},
		{"the IPv4 wildcard", "0.0.0.0", false},
		{"a private address", "10.1.2.3", false},
		{"IPv6 loopback", "::1", false},
		{"an IPv4-mapped address", "::ffff:127.0.0.2", false},
		{"an address with a port", "127.0.0.2:2375", false},
		{"empty, to pick one", "", true},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			spec := NamespaceSpec{
				Routes: map[string]Route{"r": {ToDocker: &ToDocker{ExternalIP: test.ip}}},
			}
			if err := spec.Validate(); (err == nil) != test.valid {
				t.Errorf("external_ip %q: %v, want valid %v", test.ip, err, test.valid)
			}
		})
	}
}

// TestParseDockerHost checks that ParseDockerHost reads unix:///PATH and tcp://HOST[:PORT], and
// refuses anything else.
func TestParseDockerHost(t *testing.T) {
	tests := []struct {
		name        string
		dockerHost  string
		wantNetwork string
		wantAddress string
	}{
		{"a unix socket", "unix:///var/run/docker.sock", "unix", "/var/run/docker.sock"},
		{"an IPv4 address", "tcp://127.0.0.1:2375", "tcp", "127.0.0.1:2375"},
		{"an IPv6 address", "tcp://[::1]:2376", "tcp", "[::1]:2376"},
		{"a name", "tcp://localhost:2375", "tcp", "localhost:2375"},
		{"no port", "tcp://127.0.0.1", "tcp", "127.0.0.1:2375"},
		{"port 0", "tcp://127.0.0.1:0", "", ""},
		{"a port too big", "tcp://127.0.0.1:65536", "", ""},
		{"no host", "tcp://:2375", "", ""},
		{"no path", "unix://", "", ""},
		{"a relative socket", "unix://docker.sock", "", ""},
		{"HOST:PORT", "127.0.0.1:2375", "", ""},
		{"ssh", "ssh://me@host", "", ""},
		{"a space", "tcp://a b:1", "", ""},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			network, address, err := ParseDockerHost(test.dockerHost)
			if (err == nil) != (test.wantNetwork != "") || network != test.wantNetwork ||
				address != test.wantAddress {
				t.Errorf("ParseDockerHost(%q) = %q, %q, %v; want %q, %q",
					test.dockerHost, network, address, err, test.wantNetwork, test.wantAddress)
			}
		})
	}
}

// TestInboundRoutesClash checks that from-host routes clash on one host port when their addresses
// overlap, an empty address being 127.0.0.1.
func TestInboundRoutesClash(t *testing.T) {
	tests := []struct {
		name  string
		a, b  string
		clash bool
	}{
		{
			"the default address twice",
			"from-host --external-port 32001 --internal-port 3000",
			"from-host --external-port 32001 --internal-port 4000",
			true,
		},
		{
			"loopback and the IPv4 wildcard",
			"from-host --external-ip 127.0.0.1 --external-port 32001 --internal-port 3000",
			"from-host --external-ip 0.0.0.0 --external-port 32001 --internal-port 4000",
			true,
		},
		{
			"loopback and the IPv6 wildcard",
			"from-host --external-ip 127.0.0.1 --external-port 32001 --internal-port 3000",
			"from-host --external-ip :: --external-port 32001 --internal-port 4000",
			true,
		},
		{
			"two loopback addresses",
			"from-host --external-ip 127.0.0.1 --external-port 32001 --internal-port 3000",
			"from-host --external-ip 127.0.0.2 --external-port 32001 --internal-port 4000",
			false,
		},
		{
			"the default address and loopback",
			"from-host --external-port 32001 --internal-port 3000",
			"from-host --external-ip 127.0.0.1 --external-port 32001 --internal-port 4000",
			true,
		},
		{
			"the default address and another loopback address",
			"from-host --external-port 32001 --internal-port 3000",
			"from-host --external-ip 127.0.0.2 --external-port 32001 --internal-port 4000",
			false,
		},
		{
			"IPv4 and IPv6 loopback",
			"from-host --external-ip 127.0.0.1 --external-port 32001 --internal-port 3000",
			"from-host --external-ip ::1 --external-port 32001 --internal-port 4000",
			false,
		},
		{
			"an IPv4-mapped loopback address",
			"from-host --external-ip ::ffff:127.0.0.1 --external-port 32001 --internal-port 3000",
			"from-host --external-port 32001 --internal-port 4000",
			true,
		},
		{
			"an address and a long IPv6 wildcard",
			"from-host --external-ip 127.0.0.2 --external-port 32001 --internal-port 3000",
			"from-host --external-ip 0:0:0:0:0:0:0:0 --external-port 32001 --internal-port 4000",
			true,
		},
		{
			"no host ports",
			"from-host --internal-port 3000",
			"from-host --internal-port 3000",
			false,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			routes := map[string]Route{"a": route(t, test.a), "b": route(t, test.b)}
			err := NamespaceSpec{Routes: routes}.Validate()

			clash := err != nil && strings.Contains(err.Error(), "same host port")
			if clash != test.clash {
				t.Errorf("%s and %s: %v, want a clash: %v", test.a, test.b, err, test.clash)
			}
		})
	}
}

// route parses `s` as route takes it, and fails the test if it can't.
func route(t *testing.T, s string) Route {
	t.Helper()

	route, err := parseRoute(s)
	if err != nil {
		t.Fatal(err)
	}

	return route
}

// parseRoute parses `s`, a route as String writes it, with NewRoute and Set: its kind, then each
// field as --name VALUE.
func parseRoute(s string) (Route, error) {
	words := strings.Fields(s)

	route, err := NewRoute(strings.Join(words[:min(len(words), 1)], ""))
	if err != nil {
		return Route{}, err
	}

	for i := 1; i+1 < len(words); i += 2 {
		if err := route.Set(strings.TrimPrefix(words[i], "--"), words[i+1]); err != nil {
			return Route{}, err
		}
	}

	return route, nil
}

// routeStrings writes each of `routes` as String does, by name.
func routeStrings(routes map[string]Route) map[string]string {
	s := make(map[string]string, len(routes))
	for name, route := range routes {
		s[name] = route.String()
	}

	return s
}

// TestParseCIDR checks that ParseCIDR reads ranges and bare IPs, IPv4-mapped ones as the IPv4
// ranges they map, and refuses what isn't one.
func TestParseCIDR(t *testing.T) {
	tests := []struct {
		name string
		cidr string

		// want is the range, or "" if it's refused.
		want string
	}{
		{name: "an IPv4 range", cidr: "10.1.2.3/8", want: "10.0.0.0/8"},
		{name: "an IPv6 range", cidr: "fc00::1/7", want: "fc00::/7"},
		{name: "a bare IP", cidr: "192.0.2.1", want: "192.0.2.1/32"},
		{name: "an IPv4-mapped IP", cidr: "::ffff:192.0.2.1", want: "192.0.2.1/32"},
		{name: "an IPv4-mapped range", cidr: "::ffff:192.0.2.0/120", want: "192.0.2.0/24"},
		{name: "every IPv4-mapped address", cidr: "::ffff:0:0/96", want: "0.0.0.0/0"},
		{name: "a range wider than the IPv4-mapped ones", cidr: "::ffff:0:0/95"},
		{name: "not a range", cidr: "example.com"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			prefix, err := ParseCIDR(test.cidr)
			if test.want == "" {
				if err == nil {
					t.Errorf("ParseCIDR(%q) = %s, want an error", test.cidr, prefix)
				}

				return
			}

			if err != nil || prefix.String() != test.want {
				t.Errorf("ParseCIDR(%q) = %s, %v, want %s", test.cidr, prefix, err, test.want)
			}
		})
	}
}
