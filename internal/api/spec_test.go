package api

import (
	"slices"
	"strings"
	"testing"
)

func TestSubnet(t *testing.T) {
	valid := []string{"10.0.0.0/8", "172.31.255.248/29", "192.168.127.0/24", "100.64.0.0/10"}
	for _, subnet := range valid {
		if err := (Spec{Subnet: subnet}).Validate(); err != nil {
			t.Errorf("subnet %s: %v", subnet, err)
		}
	}

	invalid := []string{
		"127.0.0.0/24", "8.8.8.0/24", "172.0.0.0/8", "10.0.0.0/30", "10.0.0.0/7", "fd00::/64",
		"nonsense",
	}
	for _, subnet := range invalid {
		err := (Spec{Subnet: subnet}).Validate()
		if err == nil || !strings.Contains(err.Error(), "private IPv4 subnet") {
			t.Errorf("subnet %s: %v, want it refused", subnet, err)
		}
	}
}

func TestMTU(t *testing.T) {
	for mtu, valid := range map[int]bool{68: true, 65520: true, 67: false, 65521: false} {
		if err := (Spec{MTU: mtu}).Validate(); (err == nil) != valid {
			t.Errorf("mtu %d: %v, want valid %v", mtu, err, valid)
		}
	}
}

func TestOneRouteToDocker(t *testing.T) {
	spec := Spec{Routes: []Route{outbound(t, "docker:127.0.0.2"), outbound(t, "docker:127.0.0.3")}}
	if spec.Validate() == nil {
		t.Error("two routes to Docker validated")
	}
}

func TestDockerDefaults(t *testing.T) {
	docker := Spec{Routes: []Route{outbound(t, "docker:127.0.0.2")}}.WithDefaults().Docker()

	if docker.ExternalAddress != DefaultDockerExternalAddress ||
		docker.InternalPort != DefaultDockerInternalPort {
		t.Errorf("Docker() = %+v, want the default address and port", docker)
	}
}

func TestValidateNamesTheRoute(t *testing.T) {
	err := (Spec{Routes: []Route{{}}}).Validate()
	if err == nil || !strings.Contains(err.Error(), "route 0, an empty route:") {
		t.Errorf("an empty route: %v, want it named", err)
	}
}

func TestWithoutDuplicates(t *testing.T) {
	in, internet := inbound(t, "32001:3000"), outbound(t, "internet")
	spec := Spec{Routes: []Route{in, internet, in, outbound(t, "host:5432"), internet}}

	got := routeStrings(spec.WithoutDuplicates().Routes)

	want := []string{"in 32001:3000", "out internet", "out host:5432"}
	if !slices.Equal(got, want) {
		t.Errorf("routes = %q, want %q", got, want)
	}
}

func TestAddRoute(t *testing.T) {
	tests := []struct {
		name string
		add  string
		want []string
	}{
		{"a route it has", "in 32001:3000", []string{"in 32001:3000", "out docker:127.0.0.2"}},
		{"the same host port", "in 32001:4000", []string{"in 32001:4000", "out docker:127.0.0.2"}},
		{
			"another host port",
			"in 32002:3000",
			[]string{"in 32001:3000", "out docker:127.0.0.2", "in 32002:3000"},
		},
		{
			"another Docker",
			"out docker:127.0.0.3",
			[]string{"in 32001:3000", "out docker:127.0.0.3"},
		},
	}

	for _, test := range tests {
		spec := Spec{Routes: []Route{inbound(t, "32001:3000"), outbound(t, "docker:127.0.0.2")}}
		spec.AddRoute(parseRoute(t, test.add))

		if got := routeStrings(spec.Routes); !slices.Equal(got, test.want) {
			t.Errorf("adding %s (%s): routes = %q, want %q", test.add, test.name, got, test.want)
		}
	}
}

// parseRoute parses a route as list writes it, "in ..." or "out ...".
func parseRoute(t *testing.T, s string) Route {
	t.Helper()

	if rest, ok := strings.CutPrefix(s, "in "); ok {
		return inbound(t, rest)
	}

	return outbound(t, strings.TrimPrefix(s, "out "))
}
