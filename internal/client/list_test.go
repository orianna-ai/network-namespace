//go:build linux || darwin

package client

import (
	"encoding/json"
	"errors"
	"testing"

	"github.com/orianna-ai/network-namespace/internal/api"
)

// TestListEntryJSON checks that a list entry is the namespace as JSON, or its name and why it
// couldn't be read.
func TestListEntryJSON(t *testing.T) {
	tests := []struct {
		name  string
		entry ListEntry
		want  string
	}{
		{
			"running",
			ListEntry{Name: "web", Namespace: api.Namespace{Name: "web"}},
			`{"name":"web","routes":null}`,
		},
		{
			"not answering",
			ListEntry{Name: "web", Err: errors.New("timed out")},
			`{"name":"web","error":"timed out"}`,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got, err := json.Marshal(test.entry)
			if err != nil || string(got) != test.want {
				t.Errorf("json.Marshal = %s, %v; want %s", got, err, test.want)
			}
		})
	}
}
