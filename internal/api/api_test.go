package api

import (
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"
	"testing/iotest"
)

func TestParseRoutes(t *testing.T) {
	tests := []struct {
		inbound bool
		s       string
		want    string
	}{
		{true, "3000", "in 3000:3000"},
		{true, "0:3000", "in 0:3000"},
		{true, "127.0.0.1:32001:3000", "in 127.0.0.1:32001:3000"},
		{true, "32001:0", ""},
		{true, "a:b:c:d", ""},
		{true, "nowhere:32001:3000", ""},
		{true, "[::1]:32001:3000", "in [::1]:32001:3000"},
		{true, "[::]:0:3000", "in [::]:0:3000"},
		{true, "[::1]:3000", ""},
		{true, "::1:32001:3000", ""},
		{true, "[127.0.0.1]:32001:3000", ""},
		{false, "internet", "out internet"},
		{false, "internet:", ""},
		{false, "host:", ""},
		{false, "host:15432:", ""},
		{false, "internet:443", "out internet:443"},
		{false, "host", "out host"},
		{false, "host:5432", "out host:5432"},
		{false, "host:15432:5432", "out host:15432:5432"},
		{false, "docker:127.0.0.2", "out docker:127.0.0.2"},
		{false, "docker", ""},
		{false, "everywhere", ""},
	}

	for _, test := range tests {
		parse := ParseOutboundRoute
		if test.inbound {
			parse = ParseInboundRoute
		}

		route, err := parse(test.s)

		got := ""
		if err == nil {
			got = route.String()
		}

		if got != test.want {
			t.Errorf("parse %q = %q, %v; want %q", test.s, got, err, test.want)
		}
	}
}

func TestValidate(t *testing.T) {
	parse := func(s string) Route {
		route, err := ParseOutboundRoute(s)
		if err != nil {
			t.Fatal(err)
		}

		return route
	}

	valid := Spec{
		Routes: []Route{parse("internet"), parse("host:15432:5432"), parse("docker:127.0.0.2")},
	}.WithDefaults()
	if err := valid.Validate(); err != nil {
		t.Fatal(err)
	}

	docker := valid.Docker()
	if docker == nil || docker.ExternalAddress != DefaultDockerExternalAddress ||
		docker.InternalPort != DefaultDockerInternalPort {
		t.Errorf("Docker() = %+v", docker)
	}

	invalid := map[string]Route{
		"no kind":                   {},
		"two kinds":                 {ToInternet: &ToInternet{}, ToHost: &ToHost{}},
		"no port inside":            {FromHost: &FromHost{ExternalPort: 80}},
		"a host port from any port": {ToHost: &ToHost{ExternalPort: 80}},
		"a bad docker external_ip":  {ToDocker: &ToDocker{ExternalIP: "nowhere"}},
	}
	for name, route := range invalid {
		if (Spec{Routes: []Route{route}}).Validate() == nil {
			t.Errorf("%s validated", name)
		}
	}

	twoDockers := Spec{Routes: []Route{parse("docker:127.0.0.2"), parse("docker:127.0.0.3")}}
	if twoDockers.Validate() == nil {
		t.Error("two routes to docker validated")
	}

	err := (Spec{Routes: []Route{{}}}).Validate()
	if err == nil || !strings.Contains(err.Error(), "route 0, an empty route:") {
		t.Errorf("an empty route: %v", err)
	}
}

func TestValidateSubnetAndMTU(t *testing.T) {
	for _, subnet := range []string{
		"10.0.0.0/8", "10.1.2.0/24", "172.16.0.0/12", "172.31.255.248/29", "192.168.127.0/24",
		"100.64.0.0/10",
	} {
		if err := (Spec{Subnet: subnet}).Validate(); err != nil {
			t.Errorf("subnet %s: %v", subnet, err)
		}
	}

	for _, subnet := range []string{
		"127.0.0.0/24", "0.0.0.0/0", "169.254.0.0/16", "8.8.8.0/24", "172.0.0.0/8",
		"192.168.0.0/8", "10.0.0.0/30", "10.0.0.0/7", "fd00::/64", "nonsense",
	} {
		err := (Spec{Subnet: subnet}).Validate()
		if err == nil || !strings.Contains(err.Error(), "private IPv4 subnet") {
			t.Errorf("subnet %s: %v, want it refused", subnet, err)
		}
	}

	for _, mtu := range []int{68, 1500, 65520} {
		if err := (Spec{MTU: mtu}).Validate(); err != nil {
			t.Errorf("mtu %d: %v", mtu, err)
		}
	}

	for _, mtu := range []int{-1, 67, 65521} {
		if err := (Spec{MTU: mtu}).Validate(); err == nil {
			t.Errorf("mtu %d validated", mtu)
		}
	}
}

func TestValidateClashes(t *testing.T) {
	inbound := func(s string) Route {
		route, err := ParseInboundRoute(s)
		if err != nil {
			t.Fatal(err)
		}

		return route
	}

	tests := []struct {
		routes []string
		clash  bool
	}{
		{[]string{"32001:3000", "32001:4000"}, true},
		{[]string{"32001:3000", "32001:3000"}, true},
		{[]string{"127.0.0.1:32001:3000", "0.0.0.0:32001:4000"}, true},
		{[]string{"127.0.0.1:32001:3000", "[::]:32001:4000"}, true},
		{[]string{"127.0.0.1:32001:3000", "127.0.0.2:32001:4000"}, false},
		{[]string{"127.0.0.1:32001:3000", "[::1]:32001:4000"}, false},
		{[]string{"0:3000", "0:3000"}, false},
	}

	for _, test := range tests {
		var spec Spec
		for _, s := range test.routes {
			spec.Routes = append(spec.Routes, inbound(s))
		}

		err := spec.Validate()

		clash := err != nil && strings.Contains(err.Error(), "same host port")
		if clash != test.clash {
			t.Errorf("%v: %v, want a clash: %v", test.routes, err, test.clash)
		}
	}
}

func TestWithoutDuplicates(t *testing.T) {
	internet, _ := ParseOutboundRoute("internet")
	host, _ := ParseOutboundRoute("host:5432")
	in, _ := ParseInboundRoute("32001:3000")

	spec := Spec{Routes: []Route{in, internet, in, host, internet}}.WithoutDuplicates()

	var got []string
	for _, route := range spec.Routes {
		got = append(got, route.String())
	}

	want := []string{"in 32001:3000", "out internet", "out host:5432"}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("routes = %q, want %q", got, want)
	}
}

func TestDecode(t *testing.T) {
	tests := []struct {
		json string
		want string
	}{
		{`{"routes": [{"to_internet": {}}]}`, ""},
		{" \n", "empty"},
		{"null", "null"},
		{`{"routes": [], "bogus": 1}`, "unknown field"},
		{`{"routes": []} {}`, "more after"},
		{`{"routes": []} x`, "more after"},
		{`{"routes": [}`, "invalid character"},
		{`[]`, "cannot unmarshal"},
	}

	for _, test := range tests {
		var spec Spec

		err := Decode(strings.NewReader(test.json), &spec)

		switch {
		case test.want == "" && err != nil:
			t.Errorf("%q: %v", test.json, err)
		case test.want == "" && len(spec.Routes) != 1:
			t.Errorf("%q: routes = %v", test.json, spec.Routes)
		case test.want != "" && (err == nil || !strings.Contains(err.Error(), test.want)):
			t.Errorf("%q: %v, want an error with %q", test.json, err, test.want)
		}
	}

	if err := Decode(strings.NewReader(""), &Namespace{}); !errors.Is(err, ErrEmpty) {
		t.Errorf("decoding nothing: %v, want ErrEmpty", err)
	}

	errRead := errors.New("read failed")
	r := io.MultiReader(strings.NewReader("{}  "), iotest.ErrReader(errRead))

	if err := Decode(r, &Spec{}); !errors.Is(err, errRead) {
		t.Errorf("a read error after the object: %v, want it wrapped", err)
	}
}

func TestCheckSocketPaths(t *testing.T) {
	if err := CheckSocketPaths("/home/user/.network-namespace", "web"); err != nil {
		t.Error(err)
	}

	err := CheckSocketPaths("/"+strings.Repeat("d", 70), "web")
	if err == nil || !strings.Contains(err.Error(), "Unix socket") {
		t.Errorf("a long path: %v", err)
	}
}

// Names that end in .exec have sockets of their own.
func TestSocketPaths(t *testing.T) {
	paths := map[string]bool{}

	for _, name := range []string{"x", "x.exec"} {
		for _, path := range []string{
			SocketPath("/d", name), ExecSocketPath("/d", name), LogPath("/d", name),
		} {
			if paths[path] {
				t.Errorf("%s is used twice", path)
			}

			paths[path] = true
		}
	}
}

func TestAddRoute(t *testing.T) {
	inbound := func(s string) Route {
		route, err := ParseInboundRoute(s)
		if err != nil {
			t.Fatal(err)
		}

		return route
	}
	outbound := func(s string) Route {
		route, err := ParseOutboundRoute(s)
		if err != nil {
			t.Fatal(err)
		}

		return route
	}

	spec := Spec{
		Routes: []Route{
			inbound("32001:3000"),
			inbound("0:3000"),
			outbound("internet"),
			outbound("docker:127.0.0.2"),
		},
	}
	for _, route := range []Route{
		inbound("32001:3000"),           // already there
		inbound("32001:4000"),           // replaces 32001:3000
		inbound("127.0.0.1:32002:3000"), // new
		inbound("0:3000"),               // already there
		outbound("internet:443"),        // new
		outbound("docker:127.0.0.3"),    // replaces docker:127.0.0.2
	} {
		spec.AddRoute(route)
	}

	var got []string
	for _, route := range spec.Routes {
		got = append(got, route.String())
	}

	want := []string{
		"in 32001:4000",
		"in 0:3000",
		"out internet",
		"out docker:127.0.0.3",
		"in 127.0.0.1:32002:3000",
		"out internet:443",
	}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("routes = %q, want %q", got, want)
	}
}

func TestValidateName(t *testing.T) {
	for _, name := range []string{"web", "my app", "pr:123", "café", "../x", "-x", "x.exec"} {
		if err := ValidateName(name); err != nil {
			t.Errorf("%q: %v", name, err)
		}
	}

	for _, name := range []string{"", "a\nb", "a\tb", "a\x00b", "a\u0085b"} {
		if ValidateName(name) == nil {
			t.Errorf("%q validated", name)
		}
	}
}
