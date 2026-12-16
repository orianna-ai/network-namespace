package api

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestReadSpec checks that ReadSpec reads a file or stdin, keeps routes given twice once, and
// says which it read when it fails.
func TestReadSpec(t *testing.T) {
	file := filepath.Join(t.TempDir(), "web.json")

	err := os.WriteFile(file, []byte(`{"name": "web", "routes": [{"to_internet": {}}]}`), 0o600)
	if err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name  string
		path  string
		stdin string
		want  string
	}{
		{"a file", file, "", ""},
		{"stdin", "-", `{"routes": [{"to_internet": {}}, {"to_internet": {}}]}`, ""},
		{"stdin with no JSON", "-", " ", "stdin is empty"},
		{"another namespace", "-", `{"name": "db", "routes": []}`, "describes db, not web"},
		{"invalid JSON", "-", `{"routes": [}`, "stdin: "},
		{"no such file", filepath.Join(t.TempDir(), "none.json"), "", "no such file"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			spec, err := ReadSpec(test.path, "web", strings.NewReader(test.stdin))

			switch {
			case test.want == "" && err != nil:
				t.Fatal(err)
			case test.want == "" && len(spec.Routes) != 1:
				t.Errorf("routes = %v, want one to the internet", spec.Routes)
			case test.want != "" && (err == nil || !strings.Contains(err.Error(), test.want)):
				t.Errorf("%v, want an error with %q", err, test.want)
			}
		})
	}
}
