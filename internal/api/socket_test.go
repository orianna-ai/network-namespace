package api

import (
	"strings"
	"testing"
)

func TestCheckSocketPaths(t *testing.T) {
	if err := CheckSocketPaths("/home/user/.network-namespace", "web"); err != nil {
		t.Error(err)
	}

	err := CheckSocketPaths("/"+strings.Repeat("d", 60), strings.Repeat("n", 40))
	if err == nil || !strings.Contains(err.Error(), "Unix socket") {
		t.Errorf("a long path: %v, want it refused", err)
	}
}

// Names that end in .exec have files of their own, apart from the namespace without .exec.
func TestSocketPathsDontOverlap(t *testing.T) {
	paths := map[string]bool{}

	for _, name := range []string{"x", "x.exec"} {
		for _, path := range []string{
			SocketPath("/d", name), ExecSocketPath("/d", name), LogPath("/d", name),
		} {
			if paths[path] {
				t.Errorf("%s is used twice", path)
			}

			paths[path] = true
		}
	}
}
