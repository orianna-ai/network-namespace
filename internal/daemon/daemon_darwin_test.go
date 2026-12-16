package daemon

import (
	"errors"
	"testing"

	"github.com/orianna-ai/network-namespace/internal/api"
)

// TestCheckSupported checks that the routes macOS can't carry are refused, and the others taken.
func TestCheckSupported(t *testing.T) {
	tests := []struct {
		name    string
		route   api.Route
		wantErr bool
	}{
		{name: "from the host", route: api.Route{FromHost: &api.FromHost{InternalPort: 3000}}},
		{name: "to the host", route: api.Route{ToHost: &api.ToHost{}}},
		{
			name:  "to the internet, blocking ranges",
			route: api.Route{ToInternet: &api.ToInternet{BlockedCIDRs: []string{"10.0.0.0/8"}}},
		},
		{
			name:    "to the internet, blocking domains",
			route:   api.Route{ToInternet: &api.ToInternet{BlockedDomains: []string{"x.example"}}},
			wantErr: true,
		},
		{name: "to Docker", route: api.Route{ToDocker: &api.ToDocker{}}},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			err := checkSupported(api.NamespaceSpec{Routes: map[string]api.Route{"r": test.route}})
			if (err != nil) != test.wantErr {
				t.Errorf("checkSupported: %v, want an error: %v", err, test.wantErr)
			}
		})
	}

	spec := api.NamespaceSpec{Routes: map[string]api.Route{
		"internet": {ToInternet: &api.ToInternet{BlockedDomains: []string{"x.example"}}},
	}}
	if err := checkSupported(spec); !errors.Is(err, ErrBlockedDomains) {
		t.Errorf("blocking domains: %v, want %v", err, ErrBlockedDomains)
	}
}
