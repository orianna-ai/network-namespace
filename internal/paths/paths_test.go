package paths

import (
	"strings"
	"testing"
)

// TestCheckSocketLengths checks that socket paths are too long only when the namespaces' folder
// makes them so, as every name hashes to the same length.
func TestCheckSocketLengths(t *testing.T) {
	tests := []struct {
		name, root string
		ok         bool
	}{
		{"a home folder", "/home/user/.network-namespace", true},
		{"a long folder", "/" + strings.Repeat("d", 70), false},
	}

	for _, test := range tests {
		err := CheckSocketLengths(test.root, "web")
		if (err == nil) != test.ok {
			t.Errorf("%s: %v, want ok %v", test.name, err, test.ok)
		}
	}
}

// TestDir checks that names that differ get files of their own, even when one name extends the
// other.
func TestDir(t *testing.T) {
	seen := map[string]bool{}

	for _, name := range []string{"x", "x.exec"} {
		for _, path := range []string{
			APISocket("/d", name), ExecSocket("/d", name), Log("/d", name), Lock("/d", name),
			NameFile("/d", name),
		} {
			if seen[path] {
				t.Errorf("%s is used twice", path)
			}

			seen[path] = true
		}
	}
}
