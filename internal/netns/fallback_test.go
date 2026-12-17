//go:build linux

package netns

import (
	"slices"
	"testing"
)

// TestDiff checks that diff finds the ports that started and stopped listening, sorted.
func TestDiff(t *testing.T) {
	tests := []struct {
		name        string
		old         []uint16
		new         []uint16
		wantAdded   []uint16
		wantRemoved []uint16
	}{
		{name: "nothing", old: nil, new: nil, wantAdded: nil, wantRemoved: nil},
		{name: "the same", old: []uint16{80}, new: []uint16{80}, wantAdded: nil, wantRemoved: nil},
		{name: "started", old: nil, new: []uint16{8080, 80}, wantAdded: []uint16{80, 8080}},
		{name: "stopped", old: []uint16{443, 80}, new: nil, wantRemoved: []uint16{80, 443}},
		{
			name:        "both",
			old:         []uint16{80, 443},
			new:         []uint16{443, 3000},
			wantAdded:   []uint16{3000},
			wantRemoved: []uint16{80},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			added, removed := diff(set(test.old), set(test.new))
			if !slices.Equal(added, test.wantAdded) || !slices.Equal(removed, test.wantRemoved) {
				t.Errorf("diff = %v, %v; want %v, %v", added, removed, test.wantAdded,
					test.wantRemoved)
			}
		})
	}
}

// set is `ports` as a set.
func set(ports []uint16) map[uint16]bool {
	result := map[uint16]bool{}
	for _, port := range ports {
		result[port] = true
	}

	return result
}
