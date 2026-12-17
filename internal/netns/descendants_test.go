//go:build linux

package netns

import (
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"testing"
)

// TestDescendants checks which processes descendants finds in a procfs.
func TestDescendants(t *testing.T) {
	tests := []struct {
		name  string
		stats map[int]string
		want  []process
	}{
		{
			name: "children-and-grandchildren",
			stats: map[int]string{
				10: "10 (helper) S 1",
				11: "11 (sh) S 10",
				12: "12 (sleep) S 11",
				13: "13 (daemon) S 10",
			},
			want: []process{{11, 10}, {12, 11}, {13, 10}},
		},
		{
			name: "zombies-left-out",
			stats: map[int]string{
				10: "10 (helper) S 1",
				11: "11 (sh) Z 10",
				12: "12 (sleep) S 10",
			},
			want: []process{{12, 10}},
		},
		{
			name: "names-with-spaces-and-parentheses",
			stats: map[int]string{
				10: "10 (helper) S 1",
				11: "11 (a) S 99 (b) S 10",
			},
			want: []process{{11, 10}},
		},
		{
			name: "other-processes-left-out",
			stats: map[int]string{
				10: "10 (helper) S 1",
				20: "20 (bash) S 1",
				21: "21 (sleep) S 20",
			},
			want: nil,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			proc := t.TempDir()

			for pid, stat := range test.stats {
				dir := filepath.Join(proc, strconv.Itoa(pid))
				if err := os.Mkdir(dir, 0o755); err != nil {
					t.Fatal(err)
				}

				err := os.WriteFile(filepath.Join(dir, "stat"), []byte(stat), 0o644)
				if err != nil {
					t.Fatal(err)
				}
			}

			if err := os.Mkdir(filepath.Join(proc, "self"), 0o755); err != nil {
				t.Fatal(err)
			}

			got, err := descendants(proc, 10)
			if err != nil {
				t.Fatal(err)
			}

			byPid := func(a, b process) int { return a.pid - b.pid }
			slices.SortFunc(got, byPid)

			if !slices.Equal(got, test.want) {
				t.Errorf("descendants = %v, want %v", got, test.want)
			}
		})
	}
}
