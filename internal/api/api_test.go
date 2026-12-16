package api

import (
	"fmt"
	"testing"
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
		{false, "internet", "out internet"},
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
