package api

import (
	"slices"
	"testing"
)

// TestPortMappingString checks that a mapping lists with its arrow pointing from the side that
// dials to the side that listens.
func TestPortMappingString(t *testing.T) {
	tests := []struct {
		name    string
		mapping PortMapping
		want    string
	}{
		{
			name:    "from the host",
			mapping: PortMapping{PortKindFromHost, 3000, "tcp", "127.0.0.1:49153"},
			want:    "from-host 3000/tcp -> 127.0.0.1:49153",
		},
		{
			name:    "to the host",
			mapping: PortMapping{PortKindToHost, 5432, "tcp", "127.0.0.1:15432"},
			want:    "to-host 5432/tcp <- 127.0.0.1:15432",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := test.mapping.String(); got != test.want {
				t.Errorf("String() = %q, want %q", got, test.want)
			}
		})
	}
}

// TestPortMappings checks which mappings status.routes make, and the order they're listed in.
func TestPortMappings(t *testing.T) {
	routes := map[string][]Route{
		"from-host": {
			{FromHost: &FromHost{ExternalIP: "127.0.0.1", ExternalPort: 41001, InternalPort: 9222}},
			{FromHost: &FromHost{ExternalIP: "::1", ExternalPort: 41002, InternalPort: 8080}},
		},
		"from-host-3000": {
			{FromHost: &FromHost{ExternalIP: "0.0.0.0", ExternalPort: 32001, InternalPort: 3000}},
		},
		"to-host":      {{ToHost: &ToHost{}}},
		"to-host-5432": {{ToHost: &ToHost{InternalPort: 15432, ExternalPort: 5432}}},
		"to-host-6379": {{ToHost: &ToHost{InternalPort: 6379, ExternalPort: 6379}}},
		"to-internet":  {{ToInternet: &ToInternet{}}},
	}

	want := []string{
		"from-host 3000/tcp -> 0.0.0.0:32001",
		"from-host 8080/tcp -> [::1]:41002",
		"from-host 9222/tcp -> 127.0.0.1:41001",
		"to-host 5432/tcp <- 127.0.0.1:15432",
		"to-host 6379/tcp <- 127.0.0.1:6379",
	}

	mappings := PortMappings(routes)

	got := make([]string, 0, len(mappings))
	for _, mapping := range mappings {
		got = append(got, mapping.String())
	}

	if !slices.Equal(got, want) {
		t.Errorf("PortMappings() = %q, want %q", got, want)
	}

	if none := PortMappings(nil); none == nil || len(none) != 0 {
		t.Errorf("PortMappings(nil) = %#v, want an empty list, which is [] in JSON", none)
	}
}

// TestFindPortMappings checks the addresses each kind finds for a port, and that a to_host route
// for every port answers for any host port that a route for a port inside doesn't take over.
func TestFindPortMappings(t *testing.T) {
	fromHost := map[string][]Route{
		"from-host": {{FromHost: &FromHost{ExternalIP: "127.0.0.1", ExternalPort: 41001,
			InternalPort: 9222}}},
		"from-host-3000": {{FromHost: &FromHost{ExternalIP: "127.0.0.1", ExternalPort: 32001,
			InternalPort: 3000}}},
		"public-3000": {{FromHost: &FromHost{ExternalIP: "0.0.0.0", ExternalPort: 32002,
			InternalPort: 3000}}},
	}
	toHost := map[string][]Route{
		"to-host-5432": {{ToHost: &ToHost{InternalPort: 15432, ExternalPort: 5432}}},
		"to-host-6379": {{ToHost: &ToHost{InternalPort: 6379, ExternalPort: 6379}}},
	}
	toEveryHostPort := map[string][]Route{
		"to-host":      {{ToHost: &ToHost{}}},
		"to-host-5432": {{ToHost: &ToHost{InternalPort: 5432, ExternalPort: 5433}}},
	}

	tests := []struct {
		name   string
		routes map[string][]Route
		kind   string
		port   uint16
		want   []string
	}{
		{"a port forwarded by its own routes", fromHost, PortKindFromHost, 3000,
			[]string{"0.0.0.0:32002", "127.0.0.1:32001"}},
		{"a port forwarded for every port", fromHost, PortKindFromHost, 9222,
			[]string{"127.0.0.1:41001"}},
		{"a port inside nothing forwards", fromHost, PortKindFromHost, 8080, nil},
		{"a host port, not a port inside", fromHost, PortKindFromHost, 32001, nil},
		{"a remapped host port", toHost, PortKindToHost, 5432, []string{"127.0.0.1:15432"}},
		{"a host port not remapped", toHost, PortKindToHost, 6379, []string{"127.0.0.1:6379"}},
		{"the remapped port inside, not the host's", toHost, PortKindToHost, 15432, nil},
		{"a host port no route reaches", toHost, PortKindToHost, 8080, nil},
		{"the other kind", toHost, PortKindFromHost, 5432, nil},
		{"any host port through every port", toEveryHostPort, PortKindToHost, 8080,
			[]string{"127.0.0.1:8080"}},
		{"a host port through its route and every port", toEveryHostPort, PortKindToHost, 5433,
			[]string{"127.0.0.1:5432", "127.0.0.1:5433"}},
		{"a host port whose port inside a route takes over", toEveryHostPort, PortKindToHost, 5432,
			nil},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			var got []string

			for _, mapping := range FindPortMappings(test.routes, test.kind, test.port) {
				if mapping.Kind != test.kind || mapping.Port != test.port ||
					mapping.Protocol != "tcp" {
					t.Errorf("found %+v for %s %d/tcp", mapping, test.kind, test.port)
				}

				got = append(got, mapping.Address)
			}

			if !slices.Equal(got, test.want) {
				t.Errorf("FindPortMappings(%s, %d) = %q, want %q", test.kind, test.port, got,
					test.want)
			}
		})
	}
}
