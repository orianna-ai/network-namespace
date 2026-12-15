package api

import "testing"

func TestParseRoutes(t *testing.T) {
	tests := []struct {
		inbound bool
		s       string
		want    string
	}{
		{true, "3000", "host:3000->namespace:3000"},
		{true, "0:3000", "host->namespace:3000"},
		{true, "127.0.0.1:32001:3000", "host:127.0.0.1:32001->namespace:3000"},
		{true, "32001:0", ""},
		{true, "a:b:c:d", ""},
		{false, "internet", "namespace->internet"},
		{false, "internet:443", "namespace->internet:443"},
		{false, "host", "namespace->host"},
		{false, "host:5432", "namespace:5432->host"},
		{false, "host:15432:5432", "namespace:5432->host:15432"},
		{false, "docker:127.0.0.2", "namespace->docker:127.0.0.2"},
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

	valid := Spec{Routes: []Route{parse("internet"), parse("host:15432:5432"), parse("docker:127.0.0.2")}}.WithDefaults()
	if err := valid.Validate(); err != nil {
		t.Fatal(err)
	}

	docker, port := valid.Docker()
	if docker == nil || docker.Upstream != DefaultDockerUpstream || port != DefaultDockerPort {
		t.Errorf("Docker() = %+v, %d", docker, port)
	}

	invalid := map[string]Route{
		"internet to the namespace": {From: Endpoint{Internet: &InternetEndpoint{}}, To: Endpoint{Namespace: &NamespaceEndpoint{Port: 80}}},
		"two kinds at one end":      {From: Endpoint{Namespace: &NamespaceEndpoint{}, Host: &HostEndpoint{}}, To: Endpoint{Internet: &InternetEndpoint{}}},
		"no port inside":            {From: Endpoint{Host: &HostEndpoint{Port: 80}}, To: Endpoint{Namespace: &NamespaceEndpoint{}}},
		"a host port from any port": {From: Endpoint{Namespace: &NamespaceEndpoint{}}, To: Endpoint{Host: &HostEndpoint{Port: 80}}},
	}
	for name, route := range invalid {
		if (Spec{Routes: []Route{route}}).Validate() == nil {
			t.Errorf("%s validated", name)
		}
	}

	if (Spec{Routes: []Route{parse("docker:127.0.0.2"), parse("docker:127.0.0.3")}}).Validate() == nil {
		t.Error("two routes to docker validated")
	}

	spec := Spec{Routes: []Route{parse("internet"), parse("host")}}
	spec.AddRoute(parse("host"))
	spec.RemoveRoutesTo(KindHost)
	if len(spec.Routes) != 1 || spec.HasRouteTo(KindHost) || !spec.HasRouteTo(KindInternet) {
		t.Errorf("after adding and removing host: %v", spec.Routes)
	}
}
