package api

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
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
		Routes: map[string]Route{
			"a": route(t, "to-docker --external-ip 127.0.0.2"),
			"b": route(t, "to-docker --external-ip 127.0.0.3"),
		},
	}
	if spec.Validate() == nil {
		t.Error("two routes to Docker validated")
	}
}

// TestSortedRoutes checks that SortedRoutes lists the spec's routes in the order of their names.
func TestSortedRoutes(t *testing.T) {
	tests := []struct {
		name   string
		routes map[string]string
		want   []string
	}{
		{name: "none", routes: nil, want: []string{}},
		{
			name:   "several",
			routes: map[string]string{"web": "to-internet", "db": "to-host", "api": "from-host"},
			want:   []string{"from-host", "to-host", "to-internet"},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			spec := NamespaceSpec{Routes: map[string]Route{}}
			for name, kind := range test.routes {
				spec.Routes[name] = route(t, kind)
			}

			routes := spec.SortedRoutes()

			got := make([]string, 0, len(routes))
			for _, r := range routes {
				got = append(got, r.String())
			}

			if !slices.Equal(got, test.want) {
				t.Errorf("SortedRoutes() = %q, want %q", got, test.want)
			}
		})
	}
}

// TestDockerDefaults checks that WithDefaults gives a route to Docker the default Docker host and
// port inside.
func TestDockerDefaults(t *testing.T) {
	docker := NamespaceSpec{
		Routes: map[string]Route{"docker": route(t, "to-docker --external-ip 127.0.0.2")},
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
			spec := NamespaceSpec{Routes: map[string]Route{"docker": route(t, test.route)}}

			got := spec.WithDockerHost("tcp://localhost:2375").ToDocker()
			if got.DockerHost != test.want {
				t.Errorf("docker_host = %q, want %q", got.DockerHost, test.want)
			}
		})
	}
}

// TestAddRoute checks that adding a route replaces the route of its name whole, that a route of
// another name is added, and that one on a host port a route of another name has is refused, with
// that route's name.
func TestAddRoute(t *testing.T) {
	tests := []struct {
		name    string
		routes  map[string]string
		addName string
		add     string
		want    map[string]string
		wantErr string
	}{
		{
			name:    "a route of its name is replaced whole",
			routes:  map[string]string{"web": "to-internet --blocked-cidr 10.0.0.0/8"},
			addName: "web",
			add:     "to-internet --blocked-cidr 1.1.1.1",
			want:    map[string]string{"web": "to-internet --blocked-cidr 1.1.1.1/32"},
		},
		{
			name: "to-docker added again keeps none of its settings",
			routes: map[string]string{
				"to-docker": "to-docker --docker-host tcp://127.0.0.1:2375 --external-ip 127.0.0.2",
			},
			addName: "to-docker",
			add:     "to-docker --external-ip 127.0.0.3",
			want:    map[string]string{"to-docker": "to-docker --external-ip 127.0.0.3"},
		},
		{
			name: "from-host on a host port a route of another name has",
			routes: map[string]string{
				"a": "from-host --external-port 32001 --internal-port 3000",
				"h": "to-host",
			},
			addName: "b",
			add:     "from-host --external-port 32001 --internal-port 4000",
			want: map[string]string{
				"a": "from-host --external-port 32001 --internal-port 3000",
				"h": "to-host",
			},
			wantErr: "host port 32001 is taken by route a",
		},
		{
			name:    "from-host on its own host port",
			routes:  map[string]string{"a": "from-host --external-port 32001 --internal-port 3000"},
			addName: "a",
			add:     "from-host --external-port 32001 --internal-port 4000",
			want:    map[string]string{"a": "from-host --external-port 32001 --internal-port 4000"},
		},
		{
			name:    "a route of another name is added",
			routes:  map[string]string{"a": "from-host --external-port 8080 --internal-port 3000"},
			addName: "b",
			add:     "from-host --external-port 8081 --internal-port 3000",
			want: map[string]string{
				"a": "from-host --external-port 8080 --internal-port 3000",
				"b": "from-host --external-port 8081 --internal-port 3000",
			},
		},
		{
			name:    "a new route to the internet blocks the defaults",
			routes:  map[string]string{},
			addName: "to-internet",
			add:     "to-internet --external-port 443",
			want: map[string]string{
				"to-internet": "to-internet --external-port 443" + defaultBlockFlags(),
			},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			spec := spec(t, test.routes)

			err := spec.AddRoute(test.addName, route(t, test.add))
			if got := fmt.Sprint(err); test.wantErr != "" && got != test.wantErr ||
				test.wantErr == "" && err != nil {
				t.Errorf("adding %s: %v, want error %q", test.add, err, test.wantErr)
			}

			if got := routeStrings(spec.Routes); !maps.Equal(got, test.want) {
				t.Errorf("adding %s: routes = %q, want %q", test.add, got, test.want)
			}
		})
	}
}

// TestValidateRoutes checks that Validate refuses a route that's invalid, and names it.
func TestValidateRoutes(t *testing.T) {
	tests := []struct {
		name      string
		routeName string
		route     Route
		want      string
	}{
		{name: "no kind", routeName: "r", route: Route{}, want: "route r, an empty route:"},
		{
			name:      "two kinds",
			routeName: "r",
			route:     Route{ToInternet: &ToInternet{}, ToHost: &ToHost{}},
			want:      "route r, a route of several kinds:",
		},
		{
			name:      "no port inside",
			routeName: "r",
			route:     Route{FromHost: &FromHost{ExternalPort: 80}},
			want:      "needs --internal-port",
		},
		{
			name:      "a host port from any port",
			routeName: "r",
			route:     Route{ToHost: &ToHost{ExternalPort: 80}},
			want:      "needs --internal-port",
		},
		{
			name:      "a name that isn't one",
			routeName: "my route",
			route:     Route{ToInternet: &ToInternet{}},
			want:      `route "my route" isn't a name`,
		},
		{
			name:      "an empty name",
			routeName: "",
			route:     Route{ToInternet: &ToInternet{}},
			want:      `route "" isn't a name`,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			err := (NamespaceSpec{Routes: map[string]Route{test.routeName: test.route}}).Validate()
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Errorf("%v, want an error with %q", err, test.want)
			}
		})
	}
}

// TestDefaultBlocks checks where a route to the internet gets DefaultBlockedCIDRs: a new route that
// names no ranges gets them, one that names some blocks exactly those, and an empty list blocks
// none, whether the spec is created or the route added. BlockingDefaults, as route's flags use,
// adds the ranges a route names to the defaults.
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
		{name: "naming some, from flags", route: some.BlockingDefaults(nil),
			want: defaultsAndSome},
		{name: "with an empty list, from flags", route: none.BlockingDefaults(nil),
			want: "to-internet"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			created := NamespaceSpec{Routes: map[string]Route{"r": test.route}}.WithDefaultBlocks()

			var added NamespaceSpec
			if err := added.AddRoute("r", test.route); err != nil {
				t.Fatal(err)
			}

			for _, spec := range []NamespaceSpec{created, added} {
				if got := spec.Routes["r"].String(); got != test.want {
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

// spec is a spec of `routes`, by name, each as route takes it.
func spec(t *testing.T, routes map[string]string) NamespaceSpec {
	t.Helper()

	spec := NamespaceSpec{Routes: map[string]Route{}}
	for name, r := range routes {
		spec.Routes[name] = route(t, r)
	}

	return spec
}
