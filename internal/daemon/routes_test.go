//go:build linux

package daemon

import (
	"errors"
	"testing"

	"github.com/orianna-ai/network-namespace/internal/api"
)

// TestChangeAfterClose checks that the routes can't change once the namespace has begun to end,
// so a change that races a delete reopens no port.
func TestChangeAfterClose(t *testing.T) {
	fromHost := api.Route{FromHost: &api.FromHost{InternalPort: 80}}

	tests := []struct {
		name   string
		change func(d *Daemon) error
	}{
		{
			name: "replace",
			change: func(d *Daemon) error {
				return d.Replace(api.NamespaceSpec{Routes: []api.Route{fromHost}})
			},
		},
		{
			name: "add",
			change: func(d *Daemon) error {
				return d.AddRoutes(api.NamespaceSpec{Routes: []api.Route{fromHost}})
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
