//go:build linux

package e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/orianna-ai/network-namespace/internal/paths"
	"github.com/orianna-ai/network-namespace/internal/unixsocket"
)

// TestConcurrentCreate checks that creates and routes of one name at once all succeed,
// whether they create the namespace or add to it, and every route given is kept.
func TestConcurrentCreate(t *testing.T) {
	c := newCLI(t)

	for _, name := range []string{"created", "updated"} {
		if name == "updated" {
			c.namespace(name)
		} else {
			t.Cleanup(func() { _ = c.command("delete", name).Run() })
		}

		var wg sync.WaitGroup

		for i := range 10 {
			wg.Go(func() {
				route := fmt.Sprintf("from-host --internal-port %d", 4000+i)

				if _, code := c.run("create", name); code != 0 {
					t.Errorf("create %s exited %d", name, code)
				}

				if out, code := c.route(name, route); code != 0 {
					t.Errorf("route %s %s exited %d: %s", name, route, code, out)
				}
			})
		}

		wg.Wait()

		out, _ := c.run("get", name)
		if ports := inboundPorts(t, out); len(ports) != 10 {
			t.Errorf("%s has inbound routes on %v, want 10", name, ports)
		}
	}
}

// TestLargeSpec checks that a spec too big for a command line still creates a namespace.
func TestLargeSpec(t *testing.T) {
	c := newCLI(t)

	routes := make([]string, 0, 4000)
	for port := 1; port <= 4000; port++ {
		routes = append(routes, fmt.Sprintf(`"db-%[1]d": {"to_host": {"internal_port": %[1]d}}`,
			port))
	}

	file := filepath.Join(t.TempDir(), "large.json")

	spec := `{"routes": {` + strings.Join(routes, ",") + `}}`
	if err := os.WriteFile(file, []byte(spec), 0o644); err != nil {
		t.Fatal(err)
	}

	if _, code := c.run("create", "large", "-f", file); code != 0 {
		t.Fatalf("create -f exited %d", code)
	}

	t.Cleanup(func() { _ = c.command("delete", "large").Run() })

	out, _ := c.run("get", "large")
	if n := strings.Count(out, "to_host"); n != 4000 {
		t.Errorf("get large has %d routes to the host, want 4000", n)
	}
}

// TestAPIRefusesBadSpecs checks that the API refuses a spec it can't read without changing the
// namespace, and answers every error in JSON.
func TestAPIRefusesBadSpecs(t *testing.T) {
	c := newCLI(t)
	c.namespace("api", "to-internet")

	socket := paths.APISocket(c.dir(), "api")
	client := &http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return unixsocket.Dial(ctx, "unix", socket)
		},
	}}

	tests := []struct {
		name               string
		method, path, body string
		status             int
	}{
		{"an unknown field", "PUT", "/v1/namespace", `{"routes": {}, "bogus": 1}`, 400},
		{"null", "PUT", "/v1/namespace", `null`, 400},
		{"two objects", "PUT", "/v1/namespace", `{"routes": {}} {}`, 400},
		{"nothing", "PUT", "/v1/namespace", ``, 400},
		{"an empty route", "PUT", "/v1/namespace", `{"routes": {"r": {}}}`, 422},
		{
			"a route name that isn't one", "PUT", "/v1/namespace",
			`{"routes": {"a b": {"to_host": {}}}}`, 422,
		},
		{
			"over the size limit", "PUT", "/v1/namespace",
			`{"routes": {}}` + strings.Repeat(" ", 17<<20), 413,
		},
		{"the wrong method", "POST", "/v1/namespace", ``, 405},
		{"an unknown path in the namespace", "PUT", "/v1/namespace/spec", `{"routes": {}}`, 404},
		{"a removal of no names", "DELETE", "/v1/namespace/routes", `{"names": []}`, 422},
		{
			"a removal of a name no route has",
			"DELETE",
			"/v1/namespace/routes",
			`{"names": ["to-host"]}`,
			404,
		},
		{"an unknown path", "GET", "/v1/nothing", ``, 404},
		{"an unclean path", "GET", "//v1/namespace", ``, 404},
		{"a trailing slash", "GET", "/v1/namespace/", ``, 404},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			request, err := http.NewRequest(
				test.method,
				"http://network-namespace"+test.path,
				strings.NewReader(test.body),
			)
			if err != nil {
				t.Fatal(err)
			}

			response, err := client.Do(request)
			if err != nil {
				t.Fatal(err)
			}

			var body struct {
				Error string `json:"error"`
			}

			err = json.NewDecoder(response.Body).Decode(&body)
			response.Body.Close()

			if response.StatusCode != test.status || err != nil || body.Error == "" {
				t.Errorf("%d, %v, %q; want %d and an error in JSON",
					response.StatusCode, err, body.Error, test.status)
			}
		})
	}

	if out, _ := c.run("get", "api"); !strings.Contains(out, "to_internet") {
		t.Errorf("a refused spec changed the routes: %s", out)
	}
}

// TestBadNames checks that names that aren't valid are refused before anything is dialled.
func TestBadNames(t *testing.T) {
	c := newCLI(t)

	for _, name := range []string{"", "a b", "a/b", "..", ".web", strings.Repeat("a", 64)} {
		for _, args := range [][]string{
			{"get", name}, {"delete", name}, {"exec", name, "true"}, {"create", name},
		} {
			if _, stderr, code := c.runWithStderr(args...); code != 125 ||
				!strings.Contains(stderr, "name") {
				t.Errorf("%q exited %d: %q", args, code, stderr)
			}
		}
	}
}

// TestLongHome checks that namespaces work when HOME is too long for their sockets' full paths.
func TestLongHome(t *testing.T) {
	c := newCLI(t)

	home := filepath.Join(c.home, strings.Repeat("d", 100))
	if err := os.Mkdir(home, 0o700); err != nil {
		t.Fatal(err)
	}

	long := cli{t: t, bin: c.bin, home: home, env: append(os.Environ(), "HOME="+home)}
	long.namespace("web")

	if out, code := long.run("exec", "web", "--", "echo", "hi"); code != 0 || out != "hi\n" {
		t.Errorf("exec with a long HOME exited %d: %q", code, out)
	}
}

// TestErrorMessages checks that each error line is prefixed, and a failed create -f says why.
func TestErrorMessages(t *testing.T) {
	c := newCLI(t)

	_, stderr, _ := c.runWithStderr("delete", "a", "b")
	for line := range strings.Lines(stderr) {
		if !strings.HasPrefix(line, "network-namespace: ") {
			t.Errorf("delete a b: %q lacks the prefix", line)
		}
	}

	command := c.command("create", "empty", "-f", "-")
	command.Stdin = bytes.NewReader(nil)

	out, _ := command.CombinedOutput()
	if !strings.Contains(string(out), "stdin is empty") {
		t.Errorf("create -f with nothing on stdin: %q", out)
	}
}

// TestStartFailure checks that a namespace that fails to start says why, in one line.
func TestStartFailure(t *testing.T) {
	c := newCLI(t)

	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()

	port := l.Addr().(*net.TCPAddr).Port

	spec := fmt.Sprintf(
		`{"routes": {"web": {"from_host": {"external_ip": "127.0.0.1", "external_port": %d, `+
			`"internal_port": 3000}}}}`,
		port,
	)

	command := c.command("create", "taken", "-f", "-")
	command.Stdin = strings.NewReader(spec)

	var stderrBuilder strings.Builder

	command.Stderr = &stderrBuilder
	_ = command.Run()

	stderr, code := stderrBuilder.String(), command.ProcessState.ExitCode()
	if code != 125 || !strings.HasPrefix(stderr, "network-namespace: taken failed to start: ") ||
		!strings.Contains(stderr, "address already in use") || strings.Count(stderr, "\n") != 1 {
		t.Errorf("create on a port in use exited %d: %q", code, stderr)
	}
}
