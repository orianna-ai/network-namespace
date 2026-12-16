//go:build linux

package daemon

import (
	"errors"
	"os"
	"testing"

	"github.com/orianna-ai/network-namespace/internal/api"
	"github.com/orianna-ai/network-namespace/internal/netns"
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
				return d.Update(api.NamespaceSpec{Routes: []api.Route{fromHost}}, false)
			},
		},
		{
			name: "add",
			change: func(d *Daemon) error {
				return d.Update(api.NamespaceSpec{Routes: []api.Route{fromHost}}, true)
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
