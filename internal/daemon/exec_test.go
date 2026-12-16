//go:build linux

package daemon

import (
	"slices"
	"testing"
)

func TestEnv(t *testing.T) {
	d := &Daemon{name: "web"}

	tests := []struct {
		name       string
		env        []string
		dockerPort uint16
		want       []string
	}{
		{"no Docker", []string{"A=1"}, 0, []string{"A=1", "NETWORK_NAMESPACE=web"}},
		{
			"a route to Docker",
			[]string{"DOCKER_HOST=unix:///var/run/docker.sock"},
			2375,
			[]string{
				"NETWORK_NAMESPACE=web",
				"COMPOSE_PROJECT_NAME=web",
				"DOCKER_HOST=tcp://127.0.0.1:2375",
			},
		},
		{
			"a route to Docker, and a Compose project set",
			[]string{"COMPOSE_PROJECT_NAME=mine"},
			2375,
			[]string{
				"COMPOSE_PROJECT_NAME=mine",
				"NETWORK_NAMESPACE=web",
				"DOCKER_HOST=tcp://127.0.0.1:2375",
			},
		},
		{
			"a namespace's name already set",
			[]string{"NETWORK_NAMESPACE=db"},
			0,
			[]string{"NETWORK_NAMESPACE=web"},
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
