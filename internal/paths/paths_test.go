package paths

import "testing"

// TestPaths checks that names that differ get files of their own, even when one name extends the
// other, and that a namespace and an IP with the same name don't share files.
func TestPaths(t *testing.T) {
	seen := map[string]bool{IPLockFile("/d", "127.0.0.1"): true, ShimDir("/d"): true}

	for _, name := range []string{"x", "x.exec", "127.0.0.1"} {
		for _, path := range []string{
			APISocket("/d", name),
			ExecSocket("/d", name),
			LogFile("/d", name),
			LockFile("/d", name),
			ShimRoutesFile("/d", name),
			PIDsDir("/d", name),
			ListeningPortsDir("/d", name),
		} {
			if seen[path] {
				t.Errorf("%s is used twice", path)
			}

			seen[path] = true
		}
	}
}
