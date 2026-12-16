//go:build linux

package e2e

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/orianna-ai/network-namespace/internal/dockerproxy"
)

// TestManyPreviewsOnOneHost runs the preview service's sequence for three previews of one
// repository on one host: create each with a route from its host port and to the host's build
// cache, boot it on the same ports as the others, find it listening, restart one under the same
// name, and delete them all.
func TestManyPreviewsOnOneHost(t *testing.T) {
	c := newCLI(t)
	needs(t, "python3")

	buildCache := strconv.Itoa(listenOnHost(t, "host"))
	ports := map[string]int{}

	start := func(name string) {
		spec := fmt.Sprintf(
			`{"routes":{"app":{"from_host":{"internal_port":%[1]d,"external_port":%[1]d}},`+
				`"build-cache":{"to_host":{"internal_port":%[2]s}}}}`,
			ports[name], buildCache,
		)
		createFrom(t, c, name, spec)
		c.start("exec", name, "--", "python3", "-c", boot, name, strconv.Itoa(ports[name]), "9999")
		waitFor(t, fmt.Sprintf("http://127.0.0.1:%d", ports[name]), name)
	}

	for _, name := range []string{"preview-1", "preview-2", "preview-3"} {
		ports[name] = freePort(t)
		start(name)

		if _, code := c.run("exec", name, "--", "python3", "-c", probe, buildCache); code != 0 {
			t.Errorf("%s didn't reach the host's build cache", name)
		}

		waitListening(t, c, name, ports[name], 9999)
	}

	if _, code := c.run("delete", "preview-1"); code != 0 {
		t.Fatal("delete preview-1 failed")
	}

	start("preview-1")

	if _, code := c.run("delete", "preview-1", "preview-2", "preview-3"); code != 0 {
		t.Fatal("delete failed")
	}

	for name, port := range ports {
		if _, err := get(fmt.Sprintf("http://127.0.0.1:%d", port)); err == nil {
			t.Errorf("%s still answers after delete", name)
		}
	}
}

// TestManyPreviewsOnOneHostWithCompose runs two previews of one repository whose boots run the
// same Compose file, from directories of the same name, publishing the same port: each reaches its
// own container on localhost, and delete removes them.
func TestManyPreviewsOnOneHostWithCompose(t *testing.T) {
	c := newCLI(t)
	needs(t, "python3")
	needsCompose(t)

	names := []string{"compose-1", "compose-2"}

	for _, name := range names {
		dir := composeApp(t, name)

		createFrom(t, c, name, `{"routes":{"docker":{"to_docker":{}}}}`)

		up := c.command("exec", name, "--", "docker", "compose", "up", "-d", "--wait")
		up.Dir = dir

		if out, err := up.CombinedOutput(); err != nil {
			t.Fatalf("%s: compose up: %v: %s", name, err, out)
		}
	}

	for _, name := range names {
		out, code := c.run("exec", name, "--", "python3", "-c", fetch, "http://127.0.0.1:5432/")
		if code != 0 || strings.TrimSpace(out) != name {
			t.Errorf("%s: localhost:5432 answered %q, want its own container", name, out)
		}
	}

	if _, code := c.run(append([]string{"delete"}, names...)...); code != 0 {
		t.Fatal("delete failed")
	}

	for _, name := range names {
		label := "label=" + dockerproxy.Label + "=" + name

		out, _ := exec.Command("docker", "ps", "-aq", "--filter", label).Output()
		if len(strings.TrimSpace(string(out))) > 0 {
			t.Errorf("%s's containers outlived it", name)
		}
	}
}

// composeApp writes a Compose project to a directory called app, of its own, whose one service
// publishes port 5432 and answers with `reply`, and returns the directory.
func composeApp(t *testing.T, reply string) string {
	t.Helper()

	dir := filepath.Join(t.TempDir(), "app")

	files := map[string]string{
		"compose.yaml": "services:\n  web:\n    image: busybox:1.36\n" +
			"    command: httpd -f -p 80 -h /www\n" +
			"    ports: [\"5432:80\"]\n    volumes: [\"./www:/www:ro\"]\n",
		"www/index.html": reply + "\n",
	}

	for path, content := range files {
		path = filepath.Join(dir, path)

		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}

		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	return dir
}
