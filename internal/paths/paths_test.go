package paths

import "testing"

// TestPaths checks that names that differ get files of their own, even when one name extends the
// other, and that no file is a Docker IP lock.
func TestPaths(t *testing.T) {
	seen := map[string]bool{DockerIPLock("/d", "127.0.0.1"): true}

	for _, name := range []string{"x", "x.exec", "127.0.0.1"} {
		for _, path := range []string{
			APISocket("/d", name), ExecSocket("/d", name), Log("/d", name), Lock("/d", name),
		} {
			if seen[path] {
				t.Errorf("%s is used twice", path)
			}

			seen[path] = true
		}
	}
}
