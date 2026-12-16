package paths

import "testing"

// TestDir checks that names that differ get files of their own, even when one name extends the
// other.
func TestDir(t *testing.T) {
	seen := map[string]bool{}

	for _, name := range []string{"x", "x.exec"} {
		dir := Dir("/d", name)
		for _, path := range []string{
			APISocket(dir), ExecSocket(dir), Log(dir), Lock(dir), NameFile(dir),
		} {
			if seen[path] {
				t.Errorf("%s is used twice", path)
			}

			seen[path] = true
		}
	}
}
