package api

import (
	"strings"
	"testing"
)

// TestValidateName checks which strings can name a namespace.
func TestValidateName(t *testing.T) {
	tests := []struct {
		name  string
		input string
		valid bool
	}{
		{"word", "web", true},
		{"punctuation", "pr-123.web_2", true},
		{"starts with a digit", "1web", true},
		{"longest", strings.Repeat("a", 63), true},
		{"empty", "", false},
		{"too long", strings.Repeat("a", 64), false},
		{"space", "my app", false},
		{"slash", "a/b", false},
		{"dot dot", "..", false},
		{"starts with a dot", ".web", false},
		{"starts with a dash", "-x", false},
		{"not ASCII", "café", false},
		{"control character", "a\nb", false},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if err := ValidateName(test.input); (err == nil) != test.valid {
				t.Errorf("ValidateName(%q) = %v, want valid: %v", test.input, err, test.valid)
			}
		})
	}
}
