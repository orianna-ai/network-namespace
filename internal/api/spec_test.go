package api

import "testing"

func TestValidateDockerExternalIP(t *testing.T) {
	tests := map[string]bool{
		"127.0.0.2":        true,
		"127.1.2.3":        true,
		"127.0.0.1":        false,
		"0.0.0.0":          false,
		"10.1.2.3":         false,
		"::1":              false,
		"::":               false,
		"::ffff:127.0.0.2": false,
		"127.0.0.2:2375":   false,
		"":                 false,
		"nowhere":          false,
	}

	for ip, valid := range tests {
		spec := Spec{Routes: []Route{{ToDocker: &ToDocker{ExternalIP: ip}}}}.WithDefaults()
		if err := spec.Validate(); (err == nil) != valid {
			t.Errorf("external_ip %q: got %v, want valid %v", ip, err, valid)
		}
	}
}
