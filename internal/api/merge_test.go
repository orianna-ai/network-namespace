package api

import "testing"

// TestKey checks that a route's key holds its kind's key fields and leaves its settings out.
func TestKey(t *testing.T) {
	tests := []struct {
		name  string
		route string
		want  string
	}{
		{
			"from-host's three fields",
			"from-host --external-ip 127.0.0.2 --external-port 8080 --internal-port 3000",
			"from-host --external-ip 127.0.0.2 --external-port 8080 --internal-port 3000",
		},
		{
			"a picked port, as given",
			"from-host --internal-port 3000",
			"from-host --internal-port 3000",
		},
		{"to-internet's lists left out", "to-internet --blocked-cidr 1.1.1.1", "to-internet"},
		{
			"to-internet's port",
			"to-internet --external-port 443 --blocked-cidr 1.1.1.1",
			"to-internet --external-port 443",
		},
		{
			"to-host's host port left out",
			"to-host --internal-port 5432 --external-port 15432",
			"to-host --internal-port 5432",
		},
		{
			"to-docker's settings left out",
			"to-docker --external-ip 127.0.0.2 --internal-port 2376",
			"to-docker",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := route(t, test.route).Key(); got != test.want {
				t.Errorf("Key() = %q, want %q", got, test.want)
			}
		})
	}
}

// TestMatchesKey checks that a filter matches a route of its kind that has each key field it
// sets, whatever the route's settings.
func TestMatchesKey(t *testing.T) {
	tests := []struct {
		name    string
		route   string
		filter  string
		matches bool
	}{
		{"the same route", "to-host --internal-port 5432", "to-host --internal-port 5432", true},
		{"only its kind", "to-host --internal-port 5432", "to-host", true},
		{
			"one key field of three",
			"from-host --external-port 8080 --internal-port 3000",
			"from-host --external-port 8080",
			true,
		},
		{"another kind", "to-host", "to-internet", false},
		{"another port", "to-host --internal-port 5432", "to-host --internal-port 6379", false},
		{"a key field it doesn't set", "to-internet", "to-internet --external-port 443", false},
		{
			"a setting isn't part of the key",
			"to-host --internal-port 5432 --external-port 15432",
			"to-host --internal-port 5432 --external-port 1",
			true,
		},
		{
			"lists aren't part of the key",
			"to-internet",
			"to-internet --blocked-cidr 1.1.1.1",
			true,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := route(t, test.route).MatchesKey(route(t, test.filter)); got != test.matches {
				t.Errorf("%s matches %s = %v", test.route, test.filter, got)
			}
		})
	}
}

// TestCheckSettings checks that a setting given to --remove must be the route's.
func TestCheckSettings(t *testing.T) {
	tests := []struct {
		name   string
		route  string
		filter string
		want   string
	}{
		{"the setting it has", "to-host --internal-port 5432 --external-port 15432",
			"to-host --internal-port 5432 --external-port 15432", ""},
		{"no setting", "to-host --internal-port 5432 --external-port 15432",
			"to-host --internal-port 5432", ""},
		{"another setting", "to-host --internal-port 5432 --external-port 15432",
			"to-host --external-port 1",
			"to-host --internal-port 5432 has --external-port 15432, not 1"},
		{"lists aren't settings", "to-internet", "to-internet --blocked-cidr 1.1.1.1", ""},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got := ""
			if err := route(t, test.route).CheckSettings(route(t, test.filter)); err != nil {
				got = err.Error()
			}

			if got != test.want {
				t.Errorf("CheckSettings = %q, want %q", got, test.want)
			}
		})
	}
}

// TestWithoutValues checks that --remove with list values removes just those.
func TestWithoutValues(t *testing.T) {
	tests := []struct {
		name   string
		route  string
		filter string
		want   string
	}{
		{
			"one value of two",
			"to-internet --blocked-cidr 1.1.1.1 --blocked-cidr 10.0.0.0/8",
			"to-internet --blocked-cidr 1.1.1.1",
			"to-internet --blocked-cidr 10.0.0.0/8",
		},
		{
			"one name of two",
			"to-internet --blocked-domain a.test --blocked-domain b.test",
			"to-internet --blocked-domain a.test",
			"to-internet --blocked-domain b.test",
		},
		{
			"a value it doesn't have",
			"to-internet --blocked-cidr 10.0.0.0/8",
			"to-internet --blocked-cidr 1.1.1.1",
			"to-internet --blocked-cidr 10.0.0.0/8",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got := route(t, test.route).WithoutValues(route(t, test.filter)).String()
			if got != test.want {
				t.Errorf("WithoutValues = %q, want %q", got, test.want)
			}
		})
	}
}
