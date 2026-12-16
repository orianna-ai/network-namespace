package daemon

import (
	"errors"
	"net/netip"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/orianna-ai/network-namespace/internal/api"
	"github.com/orianna-ai/network-namespace/internal/netns"
	"github.com/orianna-ai/network-namespace/internal/sockdiag"
)

// TestMain runs the test binary as the namespace's helper when netns starts it as one.
func TestMain(m *testing.M) {
	if len(os.Args) == 3 && os.Args[1] == netns.HelperCommand {
		os.Exit(netns.RunHelper(os.Args[2]))
	}

	os.Exit(m.Run())
}

// TestChangeAfterClose checks that the routes can't change once the namespace has begun to end,
// so a change that races a delete reopens no port.
func TestChangeAfterClose(t *testing.T) {
	fromHost := api.Route{FromHost: &api.FromHost{InternalPort: 80}}

	tests := []struct {
		name   string
		change func(d *Daemon) error
	}{
		{
			name: "update",
			change: func(d *Daemon) error {
				return d.Replace(api.NamespaceSpec{Routes: []api.Route{fromHost}})
			},
		},
		{
			name: "add",
			change: func(d *Daemon) error {
				return d.Add(api.NamespaceSpec{Routes: []api.Route{fromHost}})
			},
		},
		{
			name:   "remove",
			change: func(d *Daemon) error { return d.RemoveRoutes(fromHost) },
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			d, err := Start(t.TempDir(), "closed", api.NamespaceSpec{Routes: []api.Route{fromHost}})
			if err != nil {
				t.Skipf("can't start a namespace here: %v", err)
			}

			d.Close()

			if err := test.change(d); !errors.Is(err, ErrClosed) {
				t.Errorf("change after Close: %v, want %v", err, ErrClosed)
			}
		})
	}
}

// TestListeningPorts checks which ports status.listening_ports shows: every port listening inside,
// those forwarded to the namespace's containers too, but not the Docker API's.
func TestListeningPorts(t *testing.T) {
	loopback := netip.MustParseAddr("127.0.0.1")
	listeners := []sockdiag.Socket{
		{Address: loopback, Port: 3000},
		{Address: netip.IPv6Unspecified(), Port: 3000},
		{Address: loopback, Port: 5432},
		{Address: loopback, Port: 2375},
	}

	tests := []struct {
		name       string
		dockerPort uint16
		want       []uint16
	}{
		{name: "no-route-to-docker", dockerPort: 0, want: []uint16{2375, 3000, 5432}},
		{name: "route-to-docker", dockerPort: 2375, want: []uint16{3000, 5432}},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := listeningPorts(listeners, test.dockerPort); !slices.Equal(got, test.want) {
				t.Errorf("listeningPorts = %v, want %v", got, test.want)
			}
		})
	}
}

// TestEnvComposeProjectName checks that with a route to Docker, commands inside get a Compose
// project of the namespace's own, unless they set one, so that two namespaces running Compose in
// directories of the same name don't share containers.
func TestEnvComposeProjectName(t *testing.T) {
	tests := []struct {
		name       string
		env        []string
		dockerPort uint16
		want       string
	}{
		{name: "route-to-docker", dockerPort: 2375, want: "pr-1-web"},
		{
			name:       "set-by-the-caller",
			env:        []string{"COMPOSE_PROJECT_NAME=mine"},
			dockerPort: 2375,
			want:       "mine",
		},
		{name: "no-route-to-docker", dockerPort: 0, want: ""},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			d := &Daemon{name: "PR-1.web"}

			var got string

			for _, kv := range d.env(test.env, test.dockerPort) {
				if value, ok := strings.CutPrefix(kv, "COMPOSE_PROJECT_NAME="); ok {
					got = value
				}
			}

			if got != test.want {
				t.Errorf("COMPOSE_PROJECT_NAME = %q, want %q", got, test.want)
			}
		})
	}
}
