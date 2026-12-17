package paths

import (
	"net/netip"
	"testing"
)

// TestPaths checks that names that differ get files of their own, even when one name extends the
// other, and that a namespace and an IP with the same name don't share files.
func TestPaths(t *testing.T) {
	root := RootDir("/d")
	seen := map[string]bool{root.IP(netip.MustParseAddr("127.0.0.1")).LockFile(): true}

	for _, name := range []string{"x", "x.exec", "127.0.0.1"} {
		dir := root.Namespace(name)

		files := []string{
			dir.APISocket(), dir.ExecSocket(), dir.LogFile(), dir.LockFile(), dir.ForwardsFile(),
		}

		for _, path := range files {
			if seen[path] {
				t.Errorf("%s is used twice", path)
			}

			seen[path] = true
		}
	}
}
