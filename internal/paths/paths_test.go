package paths

import (
	"net/netip"
	"testing"
)

// TestPaths checks that names that differ get files of their own, even when one name extends the
// other, and that a namespace and an IP with the same name don't share files.
func TestPaths(t *testing.T) {
	root := Root("/d")
	seen := map[string]bool{
		root.IP(netip.MustParseAddr("127.0.0.1")).LockFile(): true,
		root.Shim(): true,
	}

	for _, name := range []string{"x", "x.exec", "127.0.0.1"} {
		dir := root.Namespace(name)

		files := []string{
			dir.APISocket(), dir.ExecSocket(), dir.LogFile(), dir.LockFile(),
			dir.ShimRoutesFile(), dir.PIDs(), dir.ListeningPorts(),
		}

		for _, path := range files {
			if seen[path] {
				t.Errorf("%s is used twice", path)
			}

			seen[path] = true
		}
	}
}

// TestNamespaceDirRoot checks that a namespace's folder knows the root that holds it.
func TestNamespaceDirRoot(t *testing.T) {
	tests := []struct {
		name string
		root Root
	}{
		{name: "web", root: "/home/me/.network-namespace"},
		{name: "pr-1.web", root: "/r"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := test.root.Namespace(test.name).Root(); got != test.root {
				t.Errorf("Root = %s, want %s", got, test.root)
			}
		})
	}
}
