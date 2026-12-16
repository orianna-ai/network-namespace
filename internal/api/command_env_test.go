package api

import (
	"slices"
	"testing"
)

// TestCommandEnv checks a command's environment inside, with and without a route to Docker.
func TestCommandEnv(t *testing.T) {
	tests := []struct {
		name       string
		env        []string
		dockerPort uint16
		want       []string
	}{
		{
			name: "no Docker",
			env:  []string{"A=1"},
			want: []string{"A=1", "NETWORK_NAMESPACE=web"},
		},
		{
			name:       "a route to Docker",
			env:        []string{"DOCKER_HOST=unix:///var/run/docker.sock"},
			dockerPort: 2375,
			want: []string{
				"NETWORK_NAMESPACE=web",
				"DOCKER_HOST=tcp://127.0.0.1:2375",
			},
		},
		{
			name: "a namespace's name already set",
			env:  []string{"NETWORK_NAMESPACE=db"},
			want: []string{"NETWORK_NAMESPACE=web"},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := CommandEnv(test.env, "web", test.dockerPort); !slices.Equal(got, test.want) {
				t.Errorf("CommandEnv = %q, want %q", got, test.want)
			}
		})
	}
}
