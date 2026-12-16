package paths

import "testing"

// TestPaths checks that names that differ get files of their own, even when one name extends the
// other, and that a namespace and an IP with the same name don't share files.
func TestPaths(t *testing.T) {
	seen := map[string]bool{IPLock("/d", "127.0.0.1"): true}

	for _, name := range []string{"x", "x.exec", "127.0.0.1"} {
		for _, path := range []string{
			APISocket("/d", name),
			ExecSocket("/d", name),
			LogFile("/d", name),
			NamespaceLock("/d", name),
		} {
			if seen[path] {
				t.Errorf("%s is used twice", path)
			}

			seen[path] = true
		}
	}
}
