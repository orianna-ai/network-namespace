//go:build linux

package e2e

import (
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/orianna-ai/network-namespace/internal/api"
)

// TestStatusDir checks that status.dir is the namespace's folder, which holds its log.
func TestStatusDir(t *testing.T) {
	c := newCLI(t)

	var namespace api.Namespace
	if err := json.Unmarshal([]byte(c.namespace("dir")), &namespace); err != nil {
		t.Fatal(err)
	}

	if want := string(c.dir().Namespace("dir")); namespace.Status.Dir != want {
		t.Errorf("status.dir = %q, want %q", namespace.Status.Dir, want)
	}

	if _, err := os.Stat(filepath.Join(namespace.Status.Dir, "log")); err != nil {
		t.Errorf("no log in status.dir: %v", err)
	}
}

// TestGetRoutes checks that routes show each route exactly as it was given, with nothing the
// namespace picked, and that status.routes show, under each route's name, the route it runs, with
// every value filled in.
func TestGetRoutes(t *testing.T) {
	c := newCLI(t)
	c.env = append(slices.Clone(c.env), "DOCKER_HOST=tcp://127.0.0.1:1")

	given := map[string]string{
		"from-host-3000": "from-host --internal-port 3000",
		"to-docker":      "to-docker --docker-host tcp://127.0.0.1:1",
		"to-host-5432":   "to-host --internal-port 5432",
		"to-internet":    "to-internet",
	}

	var namespace api.Namespace
	if err := json.Unmarshal([]byte(c.namespace("given", slices.Collect(maps.Values(given))...)),
		&namespace); err != nil {
		t.Fatal(err)
	}

	for name, route := range namespace.Routes {
		if got := route.String(); got != given[name] {
			t.Errorf("routes[%s] = %q, want %q as given", name, got, given[name])
		}
	}

	if names := slices.Sorted(maps.Keys(namespace.Status.Routes)); !slices.Equal(names,
		namespace.RouteNames()) {
		t.Errorf("status.routes are for %q, want the routes' names %q", names,
			namespace.RouteNames())
	}

	running := map[string]api.Route{}

	for name, routes := range namespace.Status.Routes {
		if len(routes) != 1 {
			t.Fatalf("status.routes[%s] = %q, want one route", name, routes)
		}

		running[name] = routes[0]
	}

	tests := []struct {
		name   string
		filled bool
	}{
		{
			name: "from-host-3000",
			filled: running["from-host-3000"].FromHost.ExternalIP == "127.0.0.1" &&
				running["from-host-3000"].FromHost.ExternalPort != 0,
		},
		{
			name: "to-docker",
			filled: running["to-docker"].ToDocker.ExternalIP != "" &&
				running["to-docker"].ToDocker.InternalPort == api.DefaultDockerInternalPort,
		},
		{name: "to-host-5432", filled: running["to-host-5432"].ToHost.ExternalPort == 5432},
		{
			name: "to-internet",
			filled: slices.Equal(running["to-internet"].ToInternet.BlockedCIDRs,
				slices.Sorted(slices.Values(api.DefaultBlockedCIDRs))),
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if !test.filled {
				t.Errorf("status.routes run %s as %q, want every value filled in", test.name,
					running[test.name])
			}
		})
	}
}
