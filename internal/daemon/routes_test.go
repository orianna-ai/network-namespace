//go:build linux

package daemon

import (
	"errors"
	"maps"
	"testing"

	"github.com/orianna-ai/network-namespace/internal/api"
	"github.com/orianna-ai/network-namespace/internal/paths"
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
				return d.replace(api.NamespaceSpec{Routes: map[string]api.Route{"web": fromHost}})
			},
		},
		{
			name: "add",
			change: func(d *Daemon) error {
				return d.AddRoutes(api.NamespaceSpec{Routes: map[string]api.Route{"web": fromHost}})
			},
		},
		{
			name:   "remove",
			change: func(d *Daemon) error { return d.RemoveRoutes([]string{"web"}) },
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			spec := api.NamespaceSpec{Routes: map[string]api.Route{"web": fromHost}}

			d, err := Start(paths.Root(t.TempDir()), "closed", spec)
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

// TestChangeRoutesByName checks that adding a route replaces the route of its name whole, and
// that removing routes removes those named, or, if a name has no route, changes nothing.
func TestChangeRoutesByName(t *testing.T) {
	toHost := api.Route{ToHost: &api.ToHost{InternalPort: 5432, ExternalPort: 15432}}
	internet := api.Route{ToInternet: &api.ToInternet{BlockedCIDRs: []string{}}}

	tests := []struct {
		name    string
		change  func(d *Daemon) error
		wantErr error
		want    map[string]string
	}{
		{
			name: "adding a route of a name it has",
			change: func(d *Daemon) error {
				return d.AddRoutes(api.NamespaceSpec{Routes: map[string]api.Route{
					"db": {ToHost: &api.ToHost{InternalPort: 5432}},
				}})
			},
			want: map[string]string{"db": "to-host --internal-port 5432", "web": "to-internet"},
		},
		{
			name:   "removing a route",
			change: func(d *Daemon) error { return d.RemoveRoutes([]string{"db"}) },
			want:   map[string]string{"web": "to-internet"},
		},
		{
			name:    "removing a name it doesn't have",
			change:  func(d *Daemon) error { return d.RemoveRoutes([]string{"db", "cache"}) },
			wantErr: ErrNoRoute,
			want: map[string]string{
				"db":  "to-host --internal-port 5432 --external-port 15432",
				"web": "to-internet",
			},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			spec := api.NamespaceSpec{Routes: map[string]api.Route{"db": toHost, "web": internet}}

			d, err := Start(paths.Root(t.TempDir()), "named", spec)
			if err != nil {
				t.Skipf("can't start a namespace here: %v", err)
			}
			defer d.Close()

			if err := test.change(d); !errors.Is(err, test.wantErr) {
				t.Errorf("change: %v, want %v", err, test.wantErr)
			}

			got := map[string]string{}
			for name, route := range d.Get().Routes {
				got[name] = route.String()
			}

			if !maps.Equal(got, test.want) {
				t.Errorf("routes = %q, want %q", got, test.want)
			}
		})
	}
}
