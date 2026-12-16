package shim

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/orianna-ai/network-namespace/internal/api"
)

// TestFormatRoutes checks the lines the library reads for each kind of route, and that a blocked
// range is written as a CIDR even when it's given as a bare IP.
func TestFormatRoutes(t *testing.T) {
	tests := []struct {
		name    string
		routes  map[string]api.Route
		want    string
		wantErr bool
	}{
		{name: "none", want: ""},
		{
			name:   "to the host on every port",
			routes: map[string]api.Route{"r": {ToHost: &api.ToHost{}}},
			want:   "host 0 0\n",
		},
		{
			name: "to a host port",
			routes: map[string]api.Route{
				"r": {ToHost: &api.ToHost{InternalPort: 5432, ExternalPort: 15432}},
			},
			want: "host 5432 15432\n",
		},
		{
			name: "to the internet, blocking ranges",
			routes: map[string]api.Route{"r": {ToInternet: &api.ToInternet{
				ExternalPort: 443,
				BlockedCIDRs: []string{"10.0.0.0/8", "192.0.2.7", "fe80::/10"},
			}}},
			want: "internet 443\nblocked 10.0.0.0/8\nblocked 192.0.2.7/32\nblocked fe80::/10\n",
		},
		{
			name:   "from the host, which the library doesn't read",
			routes: map[string]api.Route{"r": {FromHost: &api.FromHost{InternalPort: 3000}}},
			want:   "",
		},
		{
			name: "a range that isn't one",
			routes: map[string]api.Route{
				"r": {ToInternet: &api.ToInternet{BlockedCIDRs: []string{"nope"}}},
			},
			wantErr: true,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			var b strings.Builder

			err := formatRoutes(&b, test.routes)
			if (err != nil) != test.wantErr {
				t.Fatalf("formatRoutes: %v, want an error: %v", err, test.wantErr)
			}

			if !test.wantErr && b.String() != test.want {
				t.Errorf("formatRoutes = %q, want %q", b.String(), test.want)
			}
		})
	}
}

// TestWriteRoutes checks that WriteRoutes replaces the file with the routes, and leaves no
// temporary file behind.
func TestWriteRoutes(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "shim_routes.txt")

	if err := os.WriteFile(path, []byte("internet 0\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := WriteRoutes(path, map[string]api.Route{"host": {ToHost: &api.ToHost{}}}); err != nil {
		t.Fatal(err)
	}

	if data, _ := os.ReadFile(path); string(data) != "host 0 0\n" {
		t.Errorf("the file holds %q, want %q", data, "host 0 0\n")
	}

	if entries, _ := os.ReadDir(dir); len(entries) != 1 {
		t.Errorf("the folder holds %d files, want 1", len(entries))
	}
}
