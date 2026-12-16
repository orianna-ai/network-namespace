package api

import "testing"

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
