package api

import (
	"strings"
	"testing"
)

func TestParseRoute(t *testing.T) {
	tests := []struct {
		name string
		args string
		want string
	}{
		{"from the host", "from-host --internal-port 3000", "from-host --internal-port 3000"},
		{
			"from a host port and address",
			"from-host --internal-port=3000 --external-ip ::1 --external-port 32001",
			"from-host --external-ip ::1 --external-port 32001 --internal-port 3000",
		},
		{"to the internet", "to-internet", "to-internet"},
		{
			"to an internet port",
			"to-internet --external-port 443",
			"to-internet --external-port 443",
		},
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
		{"port 0 on the internet", "to-internet --external-port=0", ""},
		{"a flag without a value", "to-internet --external-port", ""},
		{"a value without a flag", "to-internet 443", ""},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got := ""
			if route, err := ParseRoute(strings.Fields(test.args)); err == nil {
				got = route.String()
			}

			if got != test.want {
				t.Errorf("ParseRoute(%q) = %q, want %q", test.args, got, test.want)
			}
		})
	}
}

func TestMatches(t *testing.T) {
	tests := []struct {
		name    string
		route   string
		filter  string
		matches bool
	}{
		{"the same route", "to-host --internal-port 5432", "to-host --internal-port 5432", true},
		{"only its kind", "to-host --internal-port 5432", "to-host", true},
		{
			"one field of two",
			"from-host --external-port 8080 --internal-port 3000",
			"from-host --external-port 8080",
			true,
		},
		{"another kind", "to-host", "to-internet", false},
		{"another port", "to-host --internal-port 5432", "to-host --internal-port 6379", false},
		{"a field it doesn't set", "to-internet", "to-internet --external-port 443", false},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := route(t, test.route).Matches(route(t, test.filter)); got != test.matches {
				t.Errorf("%s matches %s = %v", test.route, test.filter, got)
			}
		})
	}
}

func TestEqual(t *testing.T) {
	tests := []struct {
		name  string
		a, b  string
		equal bool
	}{
		{"the same fields", "to-host --internal-port 5432", "to-host --internal-port 5432", true},
		{"empty routes of one kind", "to-internet", "to-internet", true},
		{"another field", "to-host --internal-port 5432", "to-host --internal-port 6379", false},
		{"another kind", "to-internet", "to-host", false},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := route(t, test.a).Equal(route(t, test.b)); got != test.equal {
				t.Errorf("%s equal to %s = %v", test.a, test.b, got)
			}
		})
	}
}

func TestInvalidRoutes(t *testing.T) {
	tests := []struct {
		name  string
		route Route
	}{
		{"no kind", Route{}},
		{"two kinds", Route{ToInternet: &ToInternet{}, ToHost: &ToHost{}}},
		{"no port inside", Route{FromHost: &FromHost{ExternalPort: 80}}},
		{"a host port from any port", Route{ToHost: &ToHost{ExternalPort: 80}}},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if (NamespaceSpec{Routes: []Route{test.route}}).Validate() == nil {
				t.Errorf("%v validated", test.route)
			}
		})
	}
}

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
			if err := (NamespaceSpec{Routes: []Route{route}}).Validate(); err != nil {
				got = err.Error()
			}

			if (got == "") != (test.want == "") || !strings.Contains(got, test.want) {
				t.Errorf("external_ip %q: %q, want an error with %q", test.ip, got, test.want)
			}
		})
	}
}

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
			spec := NamespaceSpec{Routes: []Route{{ToDocker: &ToDocker{ExternalIP: test.ip}}}}
			if err := spec.Validate(); (err == nil) != test.valid {
				t.Errorf("external_ip %q: %v, want valid %v", test.ip, err, test.valid)
			}
		})
	}
}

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
			err := NamespaceSpec{Routes: []Route{route(t, test.a), route(t, test.b)}}.Validate()

			clash := err != nil && strings.Contains(err.Error(), "same host port")
			if clash != test.clash {
				t.Errorf("%s and %s: %v, want a clash: %v", test.a, test.b, err, test.clash)
			}
		})
	}
}

// route parses `s` as route add takes it, and fails the test if it can't.
func route(t *testing.T, s string) Route {
	t.Helper()

	route, err := ParseRoute(strings.Fields(s))
	if err != nil {
		t.Fatal(err)
	}

	return route
}

// routeStrings writes each of `routes` as String does.
func routeStrings(routes []Route) []string {
	s := make([]string, 0, len(routes))
	for _, route := range routes {
		s = append(s, route.String())
	}

	return s
}
