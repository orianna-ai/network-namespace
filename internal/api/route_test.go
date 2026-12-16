package api

import (
	"strings"
	"testing"
)

func TestParseInboundRoute(t *testing.T) {
	tests := map[string]string{
		"3000":                   "in 3000:3000",
		"0:3000":                 "in 0:3000",
		"127.0.0.1:32001:3000":   "in 127.0.0.1:32001:3000",
		"[::1]:32001:3000":       "in [::1]:32001:3000",
		"[::]:0:3000":            "in [::]:0:3000",
		"32001:0":                "",
		"a:b:c:d":                "",
		"nowhere:32001:3000":     "",
		"[::1]:3000":             "",
		"::1:32001:3000":         "",
		"[127.0.0.1]:32001:3000": "",
	}

	for s, want := range tests {
		got := ""
		if route, err := ParseInboundRoute(s); err == nil {
			got = route.String()
		}

		if got != want {
			t.Errorf("ParseInboundRoute(%q) = %q, want %q", s, got, want)
		}
	}
}

func TestParseOutboundRoute(t *testing.T) {
	tests := map[string]string{
		"internet":         "out internet",
		"internet:443":     "out internet:443",
		"host":             "out host",
		"host:5432":        "out host:5432",
		"host:15432:5432":  "out host:15432:5432",
		"docker:127.0.0.2": "out docker:127.0.0.2",
		"internet:":        "",
		"host:":            "",
		"host:15432:":      "",
		"docker":           "",
		"everywhere":       "",
	}

	for s, want := range tests {
		got := ""
		if route, err := ParseOutboundRoute(s); err == nil {
			got = route.String()
		}

		if got != want {
			t.Errorf("ParseOutboundRoute(%q) = %q, want %q", s, got, want)
		}
	}
}

func TestInvalidRoutes(t *testing.T) {
	tests := map[string]Route{
		"no kind":                   {},
		"two kinds":                 {ToInternet: &ToInternet{}, ToHost: &ToHost{}},
		"no port inside":            {FromHost: &FromHost{ExternalPort: 80}},
		"a host port from any port": {ToHost: &ToHost{ExternalPort: 80}},
	}

	for name, route := range tests {
		if (Spec{Routes: []Route{route}}).Validate() == nil {
			t.Errorf("%s validated", name)
		}
	}
}

func TestDockerExternalIP(t *testing.T) {
	tests := map[string]bool{
		"127.0.0.2":        true,
		"127.1.2.3":        true,
		"127.0.0.1":        false,
		"0.0.0.0":          false,
		"10.1.2.3":         false,
		"::1":              false,
		"::ffff:127.0.0.2": false,
		"127.0.0.2:2375":   false,
		"":                 false,
	}

	for ip, valid := range tests {
		spec := Spec{Routes: []Route{{ToDocker: &ToDocker{ExternalIP: ip}}}}
		if err := spec.Validate(); (err == nil) != valid {
			t.Errorf("external_ip %q: %v, want valid %v", ip, err, valid)
		}
	}
}

func TestInboundRoutesClash(t *testing.T) {
	tests := []struct {
		a, b  string
		clash bool
	}{
		{"32001:3000", "32001:4000", true},
		{"127.0.0.1:32001:3000", "0.0.0.0:32001:4000", true},
		{"127.0.0.1:32001:3000", "[::]:32001:4000", true},
		{"127.0.0.1:32001:3000", "127.0.0.2:32001:4000", false},
		{"127.0.0.1:32001:3000", "[::1]:32001:4000", false},
		{"0:3000", "0:3000", false},
	}

	for _, test := range tests {
		err := Spec{Routes: []Route{inbound(t, test.a), inbound(t, test.b)}}.Validate()

		clash := err != nil && strings.Contains(err.Error(), "same host port")
		if clash != test.clash {
			t.Errorf("%s and %s: %v, want a clash: %v", test.a, test.b, err, test.clash)
		}
	}
}

// inbound parses `s` as a route from the host, and fails the test if it can't.
func inbound(t *testing.T, s string) Route {
	t.Helper()

	route, err := ParseInboundRoute(s)
	if err != nil {
		t.Fatal(err)
	}

	return route
}

// outbound parses `s` as a route out of the namespace, and fails the test if it can't.
func outbound(t *testing.T, s string) Route {
	t.Helper()

	route, err := ParseOutboundRoute(s)
	if err != nil {
		t.Fatal(err)
	}

	return route
}

// routeStrings writes each of `routes` as list shows it.
func routeStrings(routes []Route) []string {
	var s []string
	for _, route := range routes {
		s = append(s, route.String())
	}

	return s
}
