//go:build linux

package netns

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
)

// TestLookPath checks that lookPath finds a command on the PATH in the command's environment,
// takes empty and relative entries from the command's directory, and fails with EACCES for a file
// that isn't executable and ENOENT for one that isn't there.
func TestLookPath(t *testing.T) {
	root := t.TempDir()
	bin, text := filepath.Join(root, "bin"), filepath.Join(root, "text")

	for _, file := range []struct {
		path string
		mode os.FileMode
	}{
		{path: filepath.Join(root, "local"), mode: 0o755},
		{path: filepath.Join(bin, "tool"), mode: 0o755},
		{path: filepath.Join(text, "tool"), mode: 0o644},
		{path: filepath.Join(text, "readme"), mode: 0o644},
	} {
		if err := os.MkdirAll(filepath.Dir(file.path), 0o755); err != nil {
			t.Fatal(err)
		}

		if err := os.WriteFile(file.path, nil, file.mode); err != nil {
			t.Fatal(err)
		}
	}

	tests := []struct {
		name    string
		command string
		path    string
		want    string
		wantErr error
	}{
		{name: "found", command: "tool", path: bin, want: filepath.Join(bin, "tool")},
		{
			name:    "the first executable one",
			command: "tool",
			path:    text + ":" + bin,
			want:    filepath.Join(bin, "tool"),
		},
		{name: "a relative entry", command: "tool", path: "bin", want: filepath.Join(bin, "tool")},
		{
			name:    "an empty entry",
			command: "local",
			path:    bin + "::",
			want:    filepath.Join(root, "local"),
		},
		{name: "not executable", command: "readme", path: text, wantErr: unix.EACCES},
		{name: "not found", command: "missing", path: bin + ":" + text, wantErr: unix.ENOENT},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got, err := lookPath(test.command, []string{"PATH=" + test.path}, root)
			if test.wantErr != nil {
				if !errors.Is(err, test.wantErr) {
					t.Errorf("lookPath(%q) = %q, %v; want %v", test.command, got, err, test.wantErr)
				}

				return
			}

			if err != nil || got != test.want {
				t.Errorf("lookPath(%q) = %q, %v; want %q", test.command, got, err, test.want)
			}
		})
	}
}
