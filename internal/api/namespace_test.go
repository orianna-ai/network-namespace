package api

import "testing"

func TestValidateName(t *testing.T) {
	for _, name := range []string{"web", "my app", "pr:123", "café", "../x", "-x", "x.exec"} {
		if err := ValidateName(name); err != nil {
			t.Errorf("%q: %v", name, err)
		}
	}

	for _, name := range []string{"", "a\nb", "a\tb", "a\x00b", "a\u0085b"} {
		if ValidateName(name) == nil {
			t.Errorf("%q validated", name)
		}
	}
}
