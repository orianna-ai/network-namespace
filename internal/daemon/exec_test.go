//go:build linux

package daemon

import (
	"slices"
	"testing"
)

// TestEnv checks a command's environment inside, with and without a route to Docker.
func TestEnv(t *testing.T) {
	d := &Daemon{name: "web"}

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
				"COMPOSE_PROJECT_NAME=web",
				"DOCKER_HOST=tcp://127.0.0.1:2375",
			},
		},
		{
			name:       "a route to Docker, and a Compose project set",
			env:        []string{"COMPOSE_PROJECT_NAME=mine"},
			dockerPort: 2375,
			want: []string{
				"COMPOSE_PROJECT_NAME=mine",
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
			if got := d.env(test.env, test.dockerPort); !slices.Equal(got, test.want) {
				t.Errorf("env = %q, want %q", got, test.want)
			}
		})
	}
}

// TestComposeProjectName checks that a namespace's name becomes a Compose project name Compose
// takes: lower case, with no dots.
func TestComposeProjectName(t *testing.T) {
	tests := []struct {
		name string
		want string
	}{
		{name: "web", want: "web"},
		{name: "PR-1.web_2", want: "pr-1-web_2"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := composeProjectName(test.name); got != test.want {
				t.Errorf("composeProjectName(%q) = %q, want %q", test.name, got, test.want)
			}
		})
	}
}
