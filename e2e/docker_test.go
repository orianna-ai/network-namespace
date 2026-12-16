//go:build linux

package e2e

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/orianna-ai/network-namespace/internal/api"
)

// TestDockerExternalIPInUse checks that two namespaces can't publish their containers' ports on the
// same address.
func TestDockerExternalIPInUse(t *testing.T) {
	c := newCLI(t)
	c.namespace("a", "to-docker --external-ip 127.0.0.2")
	c.namespace("b")

	if out, code := c.route("b", "to-docker --external-ip 127.0.0.2"); code == 0 {
		t.Fatalf("b took a's docker external_ip: %s", out)
	}

	c.route("a", "to-docker --external-ip 127.0.0.3")

	if _, code := c.route("b", "to-docker --external-ip 127.0.0.2"); code != 0 {
		t.Errorf("b couldn't take the docker external_ip a gave up: exited %d", code)
	}
}

// TestDockerRouteDefaults checks that a route to Docker with no flags reaches the Docker daemon in
// route's DOCKER_HOST and picks a free external IP, that two namespaces never pick the same one,
// and that adding the route again keeps it.
func TestDockerRouteDefaults(t *testing.T) {
	c := newCLI(t)
	c.env = append(slices.Clone(c.env), "DOCKER_HOST=tcp://127.0.0.1:1")

	c.namespace("a", "to-docker")
	c.namespace("b", "to-docker")

	a, b := dockerRoute(t, c, "a"), dockerRoute(t, c, "b")

	if a.DockerHost != "tcp://127.0.0.1:1" {
		t.Errorf("a's docker_host = %q, want route's DOCKER_HOST", a.DockerHost)
	}

	if a.ExternalIP == "" || a.ExternalIP == b.ExternalIP {
		t.Errorf("a and b picked external_ip %q and %q, want two", a.ExternalIP, b.ExternalIP)
	}

	c.route("a", "to-docker")

	if again := dockerRoute(t, c, "a"); again.ExternalIP != a.ExternalIP {
		t.Errorf("a moved from %q to %q when its route was added again", a.ExternalIP,
			again.ExternalIP)
	}
}

// dockerRoute is the route to Docker of the namespace `name`, as it runs.
func dockerRoute(t *testing.T, c cli, name string) api.ToDocker {
	t.Helper()

	out, _ := c.run("get", name)

	var namespace api.Namespace
	if err := json.Unmarshal([]byte(out), &namespace); err != nil || namespace.Status == nil {
		t.Fatalf("get %s: %q", name, out)
	}

	for _, route := range namespace.Routes {
		if route.ToDocker != nil {
			return *route.ToDocker
		}
	}

	t.Fatalf("%s has no route to Docker: %q", name, out)

	return api.ToDocker{}
}
