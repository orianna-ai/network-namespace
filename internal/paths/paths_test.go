package paths

import (
	"strings"
	"testing"
)

// TestCheckSockets checks that socket paths are too long only when the namespaces' folder makes
// them so, as every name hashes to the same length.
func TestCheckSockets(t *testing.T) {
	tests := []struct {
		name, root string
		ok         bool
	}{
		{"a home folder", "/home/user/.network-namespace", true},
		{"a long folder", "/" + strings.Repeat("d", 70), false},
	}

	for _, test := range tests {
		err := New(test.root, "web").CheckSockets()
		if (err == nil) != test.ok {
			t.Errorf("%s: %v, want ok %v", test.name, err, test.ok)
		}
	}
}

// TestNew checks that names that differ get files of their own, even when one name extends the
// other.
func TestNew(t *testing.T) {
	seen := map[string]bool{}

	for _, name := range []string{"x", "x.exec"} {
		n := New("/d", name)
		for _, path := range []string{n.Socket, n.ExecSocket, n.Log, n.Lock, n.NameFile} {
			if seen[path] {
				t.Errorf("%s is used twice", path)
			}

			seen[path] = true
		}
	}
}
