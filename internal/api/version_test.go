package api

import "testing"

// TestVersion checks that Version is the release a build names, or dev.
func TestVersion(t *testing.T) {
	tests := []struct {
		name    string
		release string
		want    string
	}{
		{"a release build", "v1.2.3", "v1.2.3"},
		{"a test build", "", "dev"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			release = test.release

			t.Cleanup(func() { release = "" })

			if got := Version(); got != test.want {
				t.Errorf("Version() = %q, want %q", got, test.want)
			}
		})
	}
}
