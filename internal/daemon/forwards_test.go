//go:build linux

package daemon

import (
	"os"
	"slices"
	"testing"

	"github.com/orianna-ai/network-namespace/internal/api"
	"github.com/orianna-ai/network-namespace/internal/paths"
)

// TestForwardedByOther checks which host ports count as another namespace's: those another
// namespace forwards on 127.0.0.1, itself or through a wildcard address, but not the namespace's
// own, those on another address, or those of a namespace without a forwards file. A forwards file
// it can't read means it can't tell.
func TestForwardedByOther(t *testing.T) {
	tests := []struct {
		name     string
		forwards map[string]string
		port     uint16
		want     bool
		wantErr  bool
	}{
		{name: "no other namespace", port: 8080, want: false},
		{
			name:     "another's port on 127.0.0.1",
			forwards: map[string]string{"b": `[{"external_ip":"127.0.0.1","external_port":8080}]`},
			port:     8080,
			want:     true,
		},
		{
			name:     "another's port on the default address",
			forwards: map[string]string{"b": `[{"external_port":8080}]`},
			port:     8080,
			want:     true,
		},
		{
			name:     "another's port on 0.0.0.0",
			forwards: map[string]string{"b": `[{"external_ip":"0.0.0.0","external_port":8080}]`},
			port:     8080,
			want:     true,
		},
		{
			name:     "another's port on ::",
			forwards: map[string]string{"b": `[{"external_ip":"::","external_port":8080}]`},
			port:     8080,
			want:     true,
		},
		{
			name:     "another's port on another address",
			forwards: map[string]string{"b": `[{"external_ip":"127.0.0.5","external_port":8080}]`},
			port:     8080,
			want:     false,
		},
		{
			name:     "another port of another's",
			forwards: map[string]string{"b": `[{"external_port":8081}]`},
			port:     8080,
			want:     false,
		},
		{
			name:     "the namespace's own port",
			forwards: map[string]string{"self": `[{"external_port":8080}]`},
			port:     8080,
			want:     false,
		},
		{
			name:     "a namespace without a forwards file",
			forwards: map[string]string{"b": ""},
			port:     8080,
			want:     false,
		},
		{
			name:     "a forwards file that doesn't parse",
			forwards: map[string]string{"b": "{"},
			port:     8080,
			wantErr:  true,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			root := paths.RootDir(t.TempDir())
			writeNamespaces(t, root, test.forwards)

			got, err := forwardedByOther(root, "self", test.port)
			if got != test.want || (err != nil) != test.wantErr {
				t.Errorf("forwardedByOther(%d) = %v, %v; want %v", test.port, got, err, test.want)
			}
		})
	}
}

// TestWriteForwards checks that readForwards reads back what writeForwards wrote, into a folder
// that didn't exist yet.
func TestWriteForwards(t *testing.T) {
	tests := []struct {
		name     string
		forwards []api.FromHost
	}{
		{name: "none", forwards: []api.FromHost{}},
		{
			name: "two",
			forwards: []api.FromHost{
				{ExternalIP: "127.0.0.1", ExternalPort: 8080, InternalPort: 80},
				{ExternalIP: "0.0.0.0", ExternalPort: 8443, InternalPort: 443},
			},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			path := paths.RootDir(t.TempDir()).Namespace("web").ForwardsFile()

			if err := writeForwards(path, test.forwards); err != nil {
				t.Fatal(err)
			}

			got, err := readForwards(path)
			if err != nil || !slices.Equal(got, test.forwards) {
				t.Errorf("readForwards = %v, %v; want %v", got, err, test.forwards)
			}
		})
	}
}

// writeNamespaces makes a folder in `root` for each namespace in `forwards`, with its forwards
// file holding its value, or none if that's empty.
func writeNamespaces(t *testing.T, root paths.RootDir, forwards map[string]string) {
	t.Helper()

	if err := os.MkdirAll(root.Namespaces(), 0o700); err != nil {
		t.Fatal(err)
	}

	for name, data := range forwards {
		dir := root.Namespace(name)
		if err := os.MkdirAll(string(dir), 0o700); err != nil {
			t.Fatal(err)
		}

		if data == "" {
			continue
		}

		if err := os.WriteFile(dir.ForwardsFile(), []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}
