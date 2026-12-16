package api

import (
	"slices"
	"strings"
	"testing"
	"time"
)

func TestSubnet(t *testing.T) {
	valid := []string{"10.0.0.0/8", "172.31.255.248/29", "192.168.127.0/24", "100.64.0.0/10"}
	for _, subnet := range valid {
		if err := (NamespaceSpec{Subnet: subnet}).Validate(); err != nil {
			t.Errorf("subnet %s: %v", subnet, err)
		}
	}

	invalid := []string{
		"127.0.0.0/24", "8.8.8.0/24", "172.0.0.0/8", "10.0.0.0/30", "10.0.0.0/7", "fd00::/64",
		"nonsense",
	}
	for _, subnet := range invalid {
		err := (NamespaceSpec{Subnet: subnet}).Validate()
		if err == nil || !strings.Contains(err.Error(), "private IPv4 subnet") {
			t.Errorf("subnet %s: %v, want it refused", subnet, err)
		}
	}
}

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

func TestMTU(t *testing.T) {
	for mtu, valid := range map[int]bool{68: true, 65520: true, 67: false, 65521: false} {
		if err := (NamespaceSpec{MTU: mtu}).Validate(); (err == nil) != valid {
			t.Errorf("mtu %d: %v, want valid %v", mtu, err, valid)
		}
	}
}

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

func TestDockerDefaults(t *testing.T) {
	docker := NamespaceSpec{
		Routes: []Route{route(t, "to-docker --external-ip 127.0.0.2")},
	}.WithDefaults().
		Docker()

	if docker.ExternalAddress != DefaultDockerExternalAddress ||
		docker.InternalPort != DefaultDockerInternalPort {
		t.Errorf("Docker() = %+v, want the default address and port", docker)
	}
}

func TestValidateNamesTheRoute(t *testing.T) {
	tests := []struct {
		name  string
		route Route
		want  string
	}{
		{"no kind", Route{}, "route 0, an empty route:"},
		{
			"two kinds",
			Route{ToInternet: &ToInternet{}, ToHost: &ToHost{}},
			"route 0, a route of several kinds:",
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

func TestWithoutDuplicates(t *testing.T) {
	in := route(t, "from-host --external-port 32001 --internal-port 3000")
	internet := route(t, "to-internet")
	spec := NamespaceSpec{
		Routes: []Route{in, internet, in, route(t, "to-host --internal-port 5432"), internet},
	}

	got := routeStrings(spec.WithoutDuplicates().Routes)

	want := []string{
		"from-host --external-port 32001 --internal-port 3000",
		"to-internet",
		"to-host --internal-port 5432",
	}
	if !slices.Equal(got, want) {
		t.Errorf("routes = %q, want %q", got, want)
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

func TestAddRoute(t *testing.T) {
	tests := []struct {
		name string
		add  string
		want []string
	}{
		{
			"a route it has",
			"from-host --external-port 32001 --internal-port 3000",
			[]string{
				"from-host --external-port 32001 --internal-port 3000",
				"to-docker --external-ip 127.0.0.2",
			},
		},
		{
			"the same host port",
			"from-host --external-port 32001 --internal-port 4000",
			[]string{
				"from-host --external-port 32001 --internal-port 4000",
				"to-docker --external-ip 127.0.0.2",
			},
		},
		{
			"another host port",
			"from-host --external-port 32002 --internal-port 3000",
			[]string{
				"from-host --external-port 32001 --internal-port 3000",
				"to-docker --external-ip 127.0.0.2",
				"from-host --external-port 32002 --internal-port 3000",
			},
		},
		{
			"another Docker",
			"to-docker --external-ip 127.0.0.3",
			[]string{
				"from-host --external-port 32001 --internal-port 3000",
				"to-docker --external-ip 127.0.0.3",
			},
		},
	}

	for _, test := range tests {
		spec := NamespaceSpec{
			Routes: []Route{
				route(t, "from-host --external-port 32001 --internal-port 3000"),
				route(t, "to-docker --external-ip 127.0.0.2"),
			},
		}
		spec.AddRoute(route(t, test.add))

		if got := routeStrings(spec.Routes); !slices.Equal(got, test.want) {
			t.Errorf("adding %s (%s): routes = %q, want %q", test.add, test.name, got, test.want)
		}
	}
}
