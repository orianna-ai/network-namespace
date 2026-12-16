//go:build linux

package daemon

import (
	"net/netip"
	"slices"
	"testing"
)

func TestEnv(t *testing.T) {
	d := &Daemon{name: "web", gateway: netip.MustParseAddr("192.168.127.1")}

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
			"Docker on the host's localhost",
			[]string{"DOCKER_HOST=tcp://localhost:1234"},
			0,
			[]string{"NETWORK_NAMESPACE=web", "DOCKER_HOST=tcp://192.168.127.1:1234"},
		},
		{
			"Docker on a loopback address with no port",
			[]string{"DOCKER_HOST=tcp://127.0.0.1"},
			0,
			[]string{"NETWORK_NAMESPACE=web", "DOCKER_HOST=tcp://192.168.127.1:2375"},
		},
		{
			"Docker on a Unix socket",
			[]string{"DOCKER_HOST=unix:///var/run/docker.sock"},
			0,
			[]string{"DOCKER_HOST=unix:///var/run/docker.sock", "NETWORK_NAMESPACE=web"},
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
