package api

import (
	"slices"
	"strings"
	"testing"
	"time"
)

// TestSubnet checks that a subnet must be an IPv4 private or shared range from /8 to /29.
func TestSubnet(t *testing.T) {
	tests := []struct {
		name   string
		subnet string
		valid  bool
	}{
		{"a /8", "10.0.0.0/8", true},
		{"a /29", "172.31.255.248/29", true},
		{"a /24", "192.168.127.0/24", true},
		{"shared address space", "100.64.0.0/10", true},
		{"loopback", "127.0.0.0/24", false},
		{"a public subnet", "8.8.8.0/24", false},
		{"wider than a private range", "172.0.0.0/8", false},
		{"too small", "10.0.0.0/30", false},
		{"too big", "10.0.0.0/7", false},
		{"IPv6", "fd00::/64", false},
		{"not a subnet", "nonsense", false},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			err := (NamespaceSpec{Subnet: test.subnet}).Validate()
			if test.valid && err != nil {
				t.Errorf("subnet %s: %v", test.subnet, err)
			}

			refused := err != nil && strings.Contains(err.Error(), "private IPv4 subnet")
			if !test.valid && !refused {
				t.Errorf("subnet %s: %v, want it refused", test.subnet, err)
			}
		})
	}
}

// TestSubnetHostBits checks that a subnet with host bits set is refused, naming the subnet to use.
func TestSubnetHostBits(t *testing.T) {
	tests := []struct {
		name   string
		subnet string
		want   string
	}{
		{"a /24", "10.0.0.5/24", "use 10.0.0.0/24"},
		{"the default's gateway", "192.168.127.1/24", "use 192.168.127.0/24"},
		{"a /29", "172.31.255.249/29", "use 172.31.255.248/29"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			err := (NamespaceSpec{Subnet: test.subnet}).Validate()
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Errorf("subnet %s: %v, want an error with %q", test.subnet, err, test.want)
			}
		})
	}
}

// TestMTU checks that an MTU must be one the link takes.
func TestMTU(t *testing.T) {
	tests := []struct {
		name  string
		mtu   int
		valid bool
	}{
		{"the smallest", 68, true},
		{"the biggest", 65520, true},
		{"too small", 67, false},
		{"too big", 65521, false},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if err := (NamespaceSpec{MTU: test.mtu}).Validate(); (err == nil) != test.valid {
				t.Errorf("mtu %d: %v, want valid %v", test.mtu, err, test.valid)
			}
		})
	}
}

// TestOneRouteToDocker checks that a spec has at most one route to Docker.
func TestOneRouteToDocker(t *testing.T) {
	spec := NamespaceSpec{
		Routes: []Route{
			route(t, "to-docker --external-ip 127.0.0.2"),
			route(t, "to-docker --external-ip 127.0.0.3"),
		},
	}
	if spec.Validate() == nil {
		t.Error("two routes to Docker validated")
	}
}

// TestDockerDefaults checks that WithDefaults gives a route to Docker the default Docker host and
// port inside.
func TestDockerDefaults(t *testing.T) {
	docker := NamespaceSpec{
		Routes: []Route{route(t, "to-docker --external-ip 127.0.0.2")},
	}.WithDefaults().
		ToDocker()

	if docker.DockerHost != DefaultDockerHost || docker.InternalPort != DefaultDockerInternalPort {
		t.Errorf("Docker() = %+v, want the default Docker host and port", docker)
	}
}

// TestWithDockerHost checks that routes to Docker that name no Docker daemon get the caller's
// DOCKER_HOST, and that the others keep theirs.
func TestWithDockerHost(t *testing.T) {
	tests := []struct {
		name  string
		route string
		want  string
	}{
		{"none named", "to-docker", "tcp://localhost:2375"},
		{"one named", "to-docker --docker-host unix:///run/d.sock", "unix:///run/d.sock"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			spec := NamespaceSpec{Routes: []Route{route(t, test.route)}}

			got := spec.WithDockerHost("tcp://localhost:2375").ToDocker()
			if got.DockerHost != test.want {
				t.Errorf("docker_host = %q, want %q", got.DockerHost, test.want)
			}
		})
	}
}

// TestWithoutDuplicatesIsLinear checks that leaving out duplicates of many routes takes time in
// proportion to their number: comparing each route with every other took 30s for 20,000.
func TestWithoutDuplicatesIsLinear(t *testing.T) {
	var spec NamespaceSpec
	for port := range 20000 {
		spec.Routes = append(spec.Routes, Route{ToHost: &ToHost{InternalPort: uint16(port + 1)}})
	}

	start := time.Now()

	if got := len(spec.WithoutDuplicates().Routes); got != 20000 {
		t.Errorf("%d routes, want 20000", got)
	}

	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Errorf("took %s, want under 2s", elapsed)
	}
}

// TestAddRoute checks that adding a route whose key a route has updates that route's settings,
// that a from_host route on a host port another has replaces it, and that other routes are added.
func TestAddRoute(t *testing.T) {
	tests := []struct {
		name   string
		routes []string
		add    string
		want   []string
	}{
		{
			name:   "a route it has",
			routes: []string{"from-host --external-port 32001 --internal-port 3000"},
			add:    "from-host --external-port 32001 --internal-port 3000",
			want:   []string{"from-host --external-port 32001 --internal-port 3000"},
		},
		{
			name:   "from-host on a host port another has replaces it",
			routes: []string{"from-host --external-port 32001 --internal-port 3000", "to-host"},
			add:    "from-host --external-port 32001 --internal-port 4000",
			want:   []string{"from-host --external-port 32001 --internal-port 4000", "to-host"},
		},
		{
			name:   "from-host on two host ports is two routes",
			routes: []string{"from-host --external-port 8080 --internal-port 3000"},
			add:    "from-host --external-port 8081 --internal-port 3000",
			want: []string{
				"from-host --external-port 8080 --internal-port 3000",
				"from-host --external-port 8081 --internal-port 3000",
			},
		},
		{
			name:   "to-host added again remaps it",
			routes: []string{"to-host --internal-port 5432 --external-port 15432"},
			add:    "to-host --internal-port 5432 --external-port 25432",
			want:   []string{"to-host --internal-port 5432 --external-port 25432"},
		},
		{
			name: "to-docker added again updates it",
			routes: []string{
				"to-docker --docker-host tcp://127.0.0.1:2375 --external-ip 127.0.0.2",
			},
			add: "to-docker --external-ip 127.0.0.3",
			want: []string{
				"to-docker --docker-host tcp://127.0.0.1:2375 --external-ip 127.0.0.3",
			},
		},
		{
			name:   "to-internet's blocks merge",
			routes: []string{"to-internet --blocked-cidr 10.0.0.0/8"},
			add:    "to-internet --blocked-cidr 1.1.1.1",
			want:   []string{"to-internet --blocked-cidr 1.1.1.1/32 --blocked-cidr 10.0.0.0/8"},
		},
		{
			name:   "to-internet's blocked names merge",
			routes: []string{"to-internet --blocked-domain b.test --blocked-cidr 1.1.1.1"},
			add:    "to-internet --blocked-domain a.test",
			want: []string{"to-internet --blocked-cidr 1.1.1.1/32 --blocked-domain a.test " +
				"--blocked-domain b.test"},
		},
		{
			name:   "a block it has is added once",
			routes: []string{"to-internet --blocked-cidr 1.1.1.1"},
			add:    "to-internet --blocked-cidr 1.1.1.1/32",
			want:   []string{"to-internet --blocked-cidr 1.1.1.1/32"},
		},
		{
			name:   "to-internet on one port is another route",
			routes: []string{"to-internet --blocked-cidr 1.1.1.1"},
			add:    "to-internet --external-port 443",
			want: []string{
				"to-internet --blocked-cidr 1.1.1.1/32",
				"to-internet --external-port 443" + defaultBlockFlags(),
			},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			spec := spec(t, test.routes...)
			spec.AddRoute(route(t, test.add))

			if got := routeStrings(spec.Routes); !slices.Equal(got, test.want) {
				t.Errorf("adding %s: routes = %q, want %q", test.add, got, test.want)
			}
		})
	}
}

// TestWithoutDuplicates checks that routes given twice are kept once, and that routes of one key
// merge into the first.
func TestWithoutDuplicates(t *testing.T) {
	tests := []struct {
		name   string
		routes []string
		want   []string
	}{
		{
			name: "the same routes",
			routes: []string{
				"from-host --external-port 32001 --internal-port 3000", "to-internet",
				"from-host --external-port 32001 --internal-port 3000",
				"to-host --internal-port 5432", "to-internet",
			},
			want: []string{
				"from-host --external-port 32001 --internal-port 3000", "to-internet",
				"to-host --internal-port 5432",
			},
		},
		{
			name: "routes of one key",
			routes: []string{
				"to-internet --blocked-cidr 10.0.0.0/8", "to-host",
				"to-internet --blocked-cidr 1.1.1.1",
			},
			want: []string{
				"to-internet --blocked-cidr 1.1.1.1/32 --blocked-cidr 10.0.0.0/8", "to-host",
			},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got := routeStrings(spec(t, test.routes...).WithoutDuplicates().Routes)
			if !slices.Equal(got, test.want) {
				t.Errorf("routes = %q, want %q", got, test.want)
			}
		})
	}
}

// TestValidateRoutes checks that Validate refuses a route that's invalid, and names it.
func TestValidateRoutes(t *testing.T) {
	tests := []struct {
		name  string
		route Route
		want  string
	}{
		{name: "no kind", route: Route{}, want: "route 0, an empty route:"},
		{
			name:  "two kinds",
			route: Route{ToInternet: &ToInternet{}, ToHost: &ToHost{}},
			want:  "route 0, a route of several kinds:",
		},
		{
			name:  "no port inside",
			route: Route{FromHost: &FromHost{ExternalPort: 80}},
			want:  "needs --internal-port",
		},
		{
			name:  "a host port from any port",
			route: Route{ToHost: &ToHost{ExternalPort: 80}},
			want:  "needs --internal-port",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			err := (NamespaceSpec{Routes: []Route{test.route}}).Validate()
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Errorf("%v, want an error with %q", err, test.want)
			}
		})
	}
}

// TestDefaultBlocks checks where a route to the internet gets DefaultBlockedCIDRs: a new route that
// names no ranges gets them, one that names some blocks exactly those, and an empty list blocks
// none, whether the spec is created or the route added. AlsoBlockingDefaults, as route's flags
// use, adds the ranges a route names to the defaults.
func TestDefaultBlocks(t *testing.T) {
	none := Route{ToInternet: &ToInternet{BlockedCIDRs: []string{}}}
	some := route(t, "to-internet --blocked-cidr 1.1.1.1")
	defaultsAndSome := "to-internet" + strings.Replace(defaultBlockFlags(),
		" --blocked-cidr 10.0.0.0/8", " --blocked-cidr 1.1.1.1/32 --blocked-cidr 10.0.0.0/8", 1)

	tests := []struct {
		name  string
		route Route
		want  string
	}{
		{name: "naming no ranges", route: route(t, "to-internet"),
			want: "to-internet" + defaultBlockFlags()},
		{name: "naming some", route: some, want: "to-internet --blocked-cidr 1.1.1.1/32"},
		{name: "with an empty list", route: none, want: "to-internet"},
		{name: "naming some, from flags", route: some.AlsoBlockingDefaults(),
			want: defaultsAndSome},
		{name: "with an empty list, from flags", route: none.AlsoBlockingDefaults(),
			want: "to-internet"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			created := NamespaceSpec{Routes: []Route{test.route}}.WithDefaultBlocks()

			var added NamespaceSpec
			added.AddRoute(test.route)

			for _, spec := range []NamespaceSpec{created, added} {
				if got := spec.Routes[0].String(); got != test.want {
					t.Errorf("route = %q, want %q", got, test.want)
				}
			}
		})
	}
}

// defaultBlockFlags are DefaultBlockedCIDRs as String writes a route's flags.
func defaultBlockFlags() string {
	cidrs := slices.Sorted(slices.Values(DefaultBlockedCIDRs))

	return " --blocked-cidr " + strings.Join(cidrs, " --blocked-cidr ")
}

// spec is a spec of `routes`, each as route takes it.
func spec(t *testing.T, routes ...string) NamespaceSpec {
	t.Helper()

	var spec NamespaceSpec
	for _, r := range routes {
		spec.Routes = append(spec.Routes, route(t, r))
	}

	return spec
}
