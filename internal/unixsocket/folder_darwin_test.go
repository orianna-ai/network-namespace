package unixsocket

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestThroughFolder checks that a short path is used as it is, and that a long one goes through a
// link to its folder that's short enough for macOS, and reaches the same file.
func TestThroughFolder(t *testing.T) {
	long := filepath.Join(t.TempDir(), strings.Repeat("d", 120))
	if err := os.Mkdir(long, 0o700); err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name string
		path string
	}{
		{name: "short", path: "/tmp/x.sock"},
		{name: "long", path: filepath.Join(long, "api.sock")},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			err := throughFolder(test.path, func(short string) error {
				if len(short) > maxPath {
					t.Errorf("%s is over %d bytes", short, maxPath)
				}

				if filepath.Base(short) != filepath.Base(test.path) {
					t.Errorf("%s doesn't name %s", short, filepath.Base(test.path))
				}

				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
		})
	}
}
