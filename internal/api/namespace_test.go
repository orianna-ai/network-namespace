package api

import "testing"

// Any name is valid unless it's empty or has a control character.
func TestValidateName(t *testing.T) {
	tests := map[string]bool{
		"web":      true,
		"my app":   true,
		"pr:123":   true,
		"café":     true,
		"../x":     true,
		"-x":       true,
		"x.exec":   true,
		"":         false,
		"a\nb":     false,
		"a\tb":     false,
		"a\x00b":   false,
		"a\u0085b": false,
	}

	for name, valid := range tests {
		if err := ValidateName(name); (err == nil) != valid {
			t.Errorf("ValidateName(%q) = %v, want valid: %v", name, err, valid)
		}
	}
}
