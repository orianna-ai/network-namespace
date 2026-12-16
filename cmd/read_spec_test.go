package cmd

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestReadSpec checks that readSpec reads a file or stdin, and says which it read when it fails.
func TestReadSpec(t *testing.T) {
	file := filepath.Join(t.TempDir(), "web.json")

	data := `{"name": "web", "routes": {"web": {"to_internet": {}}}}`

	err := os.WriteFile(file, []byte(data), 0o600)
	if err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name  string
		path  string
		stdin string
		want  string
	}{
		{name: "a file", path: file},
		{
			name:  "stdin",
			path:  "-",
			stdin: `{"routes": {"web": {"to_internet": {}}}}`,
		},
		{name: "stdin with no JSON", path: "-", stdin: " ", want: "stdin is empty"},
		{
			name:  "another namespace",
			path:  "-",
			stdin: `{"name": "db", "routes": {}}`,
			want:  "describes db, not web",
		},
		{name: "invalid JSON", path: "-", stdin: `{"routes": {]}`, want: "stdin: "},
		{name: "no such file", path: filepath.Join(t.TempDir(), "none.json"), want: "no such file"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			spec, err := readSpec(test.path, "web", strings.NewReader(test.stdin))

			switch {
			case test.want == "" && err != nil:
				t.Fatal(err)
			case test.want == "" && (len(spec.Routes) != 1 || spec.Routes["web"].ToInternet == nil):
				t.Errorf("routes = %v, want one to the internet named web", spec.Routes)
			case test.want != "" && (err == nil || !strings.Contains(err.Error(), test.want)):
				t.Errorf("%v, want an error with %q", err, test.want)
			}
		})
	}
}
