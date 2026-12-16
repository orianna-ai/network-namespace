package paths

import "testing"

// TestDir checks that names that differ get files of their own, even when one name extends the
// other, and that no file is a Docker IP lock.
func TestDir(t *testing.T) {
	seen := map[string]bool{DockerIPLock("/d", "127.0.0.1"): true}

	for _, name := range []string{"x", "x.exec", "127.0.0.1"} {
		dir := Dir("/d", name)
		for _, path := range []string{APISocket(dir), ExecSocket(dir), Log(dir), Lock(dir)} {
			if seen[path] {
				t.Errorf("%s is used twice", path)
			}

			seen[path] = true
		}
	}
}
