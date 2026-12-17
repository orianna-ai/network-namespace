//go:build linux

package e2e

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/orianna-ai/network-namespace/internal/api"
)

// TestDockerExternalIPInUse checks that two namespaces can't publish their containers' ports on the
// same address.
func TestDockerExternalIPInUse(t *testing.T) {
	c := newCLI(t)
	c.namespace("a", "to-docker --external-ip 127.0.0.2")
	c.namespace("b")

	if code := c.route("b", "to-docker --external-ip 127.0.0.2"); code == 0 {
		t.Fatal("b took a's docker external_ip")
	}

	c.route("a", "to-docker --external-ip 127.0.0.3")

	if code := c.route("b", "to-docker --external-ip 127.0.0.2"); code != 0 {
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

	for _, routes := range namespace.Status.Routes {
		for _, route := range routes {
			if route.ToDocker != nil {
				return *route.ToDocker
			}
		}
	}

	t.Fatalf("%s has no route to Docker: %q", name, out)

	return api.ToDocker{}
}

// TestDockerNamesPerNamespace runs one Compose project, with a fixed project name, container name,
// network and volume, in two namespaces at once: each sees only its own, by the names the Compose
// file gives, reaches its own container by that name in DNS, and takes down only its own.
func TestDockerNamesPerNamespace(t *testing.T) {
	c := newCLI(t)
	needs(t, "python3")
	needsCompose(t)

	names := []string{"names-1", "names-2"}
	dirs := map[string]string{}
	compose := func(name string, args ...string) (string, error) {
		command := c.command(append([]string{"exec", name, "--", "docker", "compose", "-p",
			"shared"}, args...)...)
		command.Dir = dirs[name]
		out, err := command.CombinedOutput()

		return string(out), err
	}

	for _, name := range names {
		dirs[name] = namedComposeApp(t, name)
		c.namespace(name, "to-docker")

		if out, err := compose(name, "up", "-d", "--wait"); err != nil {
			t.Fatalf("%s: compose up: %v: %s", name, err, out)
		}
	}

	for _, name := range names {
		checks := []struct {
			args []string
			want string
		}{
			{args: []string{"docker", "ps", "--format", "{{.Names}}"}, want: "db"},
			{
				args: []string{"docker", "volume", "ls", "--format", "{{.Name}}"},
				want: "shared_data",
			},
			{args: []string{"docker", "exec", "db", "cat", "/www/index.html"}, want: name},
			{
				args: []string{"docker", "run", "--rm", "--network", "shared_default",
					"busybox:1.36", "wget", "-qO-", "http://db/"},
				want: name,
			},
		}

		for _, check := range checks {
			out, code := c.run(append([]string{"exec", name, "--"}, check.args...)...)
			if code != 0 || strings.TrimSpace(out) != check.want {
				t.Errorf("%s: %s = %q, want %q", name, strings.Join(check.args, " "), out,
					check.want)
			}
		}
	}

	if out, err := compose(names[0], "down", "-v"); err != nil {
		t.Fatalf("%s: compose down: %v: %s", names[0], err, out)
	}

	out, code := c.run("exec", names[1], "--", "python3", "-c", fetch, "http://127.0.0.1:5432/")
	if code != 0 || strings.TrimSpace(out) != names[1] {
		t.Errorf("%s answered %q after %s's compose down, want itself", names[1], out, names[0])
	}

	if _, code := c.run(append([]string{"delete"}, names...)...); code != 0 {
		t.Fatal("delete failed")
	}
}

// TestDockerHexNames checks that a container or volume whose name looks like a short ID can be
// used by that name.
func TestDockerHexNames(t *testing.T) {
	c := newCLI(t)
	needsCompose(t)
	c.namespace("hex", "to-docker")

	steps := [][]string{
		{"docker", "run", "-d", "--name", "deadbeefcafe", "busybox:1.36", "sleep", "60"},
		{"docker", "inspect", "-f", "{{.Name}}", "deadbeefcafe"},
		{"docker", "rm", "-f", "deadbeefcafe"},
		{"docker", "volume", "create", "cafebabe1234"},
		{"docker", "volume", "inspect", "-f", "{{.Name}}", "cafebabe1234"},
		{"docker", "volume", "rm", "cafebabe1234"},
	}

	for _, step := range steps {
		if out, code := c.run(append([]string{"exec", "hex", "--"}, step...)...); code != 0 {
			t.Errorf("%s: exited %d: %s", strings.Join(step, " "), code, out)
		}
	}

	if _, code := c.run("delete", "hex"); code != 0 {
		t.Fatal("delete failed")
	}
}

// TestDockerOtherNamespacesObjects checks that a namespace finds no container, network or volume
// another namespace created, even by the name Docker stores it under, and still finds the host's.
func TestDockerOtherNamespacesObjects(t *testing.T) {
	c := newCLI(t)
	needsCompose(t)
	c.namespace("own", "to-docker")
	c.namespace("other", "to-docker")

	host := "host-" + filepath.Base(filepath.Dir(t.TempDir()))
	if out, err := exec.Command("docker", "volume", "create", host).CombinedOutput(); err != nil {
		t.Fatalf("docker volume create %s: %v: %s", host, err, out)
	}

	t.Cleanup(func() { _ = exec.Command("docker", "volume", "rm", host).Run() })

	for _, step := range [][]string{
		{"docker", "run", "-d", "--name", "db", "busybox:1.36", "sleep", "60"},
		{"docker", "network", "create", "net"},
		{"docker", "volume", "create", "data"},
	} {
		if out, code := c.run(append([]string{"exec", "other", "--"}, step...)...); code != 0 {
			t.Fatalf("other: %s: exited %d: %s", strings.Join(step, " "), code, out)
		}
	}

	checks := []struct {
		args []string
		want int
	}{
		{args: []string{"docker", "inspect", "db.other"}, want: 1},
		{args: []string{"docker", "exec", "db.other", "true"}, want: 1},
		{args: []string{"docker", "rm", "-f", "db.other"}, want: 0},
		{args: []string{"docker", "network", "inspect", "net.other"}, want: 1},
		{args: []string{"docker", "volume", "rm", "data.other"}, want: 1},
		{args: []string{"docker", "volume", "inspect", host}, want: 0},
	}

	for _, check := range checks {
		out, code := c.run(append([]string{"exec", "own", "--"}, check.args...)...)
		if code != check.want {
			t.Errorf("own: %s exited %d, want %d: %s", strings.Join(check.args, " "), code,
				check.want, out)
		}
	}

	if out, code := c.run("exec", "other", "--", "docker", "inspect", "db"); code != 0 {
		t.Errorf("own removed other's db: %s", out)
	}

	if _, code := c.run("delete", "own", "other"); code != 0 {
		t.Fatal("delete failed")
	}
}

// namedComposeApp writes a Compose project to a directory of its own, whose one service has the
// container name db, publishes port 5432, keeps a volume called data, and answers with `reply`,
// and returns the directory.
func namedComposeApp(t *testing.T, reply string) string {
	t.Helper()

	dir := composeApp(t, reply)
	compose := "services:\n  web:\n    image: busybox:1.36\n    container_name: db\n" +
		"    command: httpd -f -p 80 -h /www\n" +
		"    ports: [\"5432:80\"]\n    volumes: [\"./www:/www:ro\", \"data:/data\"]\n" +
		"volumes:\n  data: {}\n"

	if err := os.WriteFile(filepath.Join(dir, "compose.yaml"), []byte(compose), 0o644); err != nil {
		t.Fatal(err)
	}

	return dir
}
