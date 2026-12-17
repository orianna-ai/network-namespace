//go:build linux

package e2e

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/orianna-ai/network-namespace/internal/api"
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

				if code := c.route(name, route); code != 0 {
					t.Errorf("route %s %s exited %d", name, route, code)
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

// TestAPIRefusesBadSpecs checks that the API refuses a spec it can't read without changing the
// namespace, and answers every error in JSON.
func TestAPIRefusesBadSpecs(t *testing.T) {
	c := newCLI(t)
	c.namespace("api", "to-internet")

	socket := c.dir().Namespace("api").APISocket()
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
		{"an unknown field", "PATCH", "/v1/namespace", `{"routes": {}, "bogus": 1}`, 400},
		{"null", "PATCH", "/v1/namespace", `null`, 400},
		{"two objects", "PATCH", "/v1/namespace", `{"routes": {}} {}`, 400},
		{"nothing", "PATCH", "/v1/namespace", ``, 400},
		{"an empty route", "PATCH", "/v1/namespace", `{"routes": {"r": {}}}`, 422},
		{
			"a route name that isn't one", "PATCH", "/v1/namespace",
			`{"routes": {"a b": {"to_host": {}}}}`, 422,
		},
		{
			"over the size limit", "PATCH", "/v1/namespace",
			`{"routes": {}}` + strings.Repeat(" ", 17<<20), 413,
		},
		{"the wrong method", "POST", "/v1/namespace", ``, 405},
		{"a replace, which the API doesn't take", "PUT", "/v1/namespace", `{"routes": {}}`, 405},
		{"an unknown path in the namespace", "PATCH", "/v1/namespace/spec", `{"routes": {}}`, 404},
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

// TestErrorMessages checks that each error line is prefixed.
func TestErrorMessages(t *testing.T) {
	c := newCLI(t)

	_, stderr, _ := c.runWithStderr("delete", "a", "b")
	for line := range strings.Lines(stderr) {
		if !strings.HasPrefix(line, "network-namespace: ") {
			t.Errorf("delete a b: %q lacks the prefix", line)
		}
	}
}

// TestRouteOnPortInUse checks that a route from the host on a port something else on the host
// listens on says why it failed, in one line.
func TestRouteOnPortInUse(t *testing.T) {
	c := newCLI(t)
	c.namespace("taken")

	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()

	port := l.Addr().(*net.TCPAddr).Port

	_, stderr, code := c.runWithStderr("route", "taken", "from-host", "--internal-port", "3000",
		"--external-port", strconv.Itoa(port))
	if code != 125 || !strings.HasPrefix(stderr, "network-namespace: ") ||
		!strings.Contains(stderr, "address already in use") || strings.Count(stderr, "\n") != 1 {
		t.Errorf("route on a port in use exited %d: %q", code, stderr)
	}
}

// TestCreatePrintsNothing checks that create prints nothing on success, whether it starts the
// namespace or finds it running, and that get then prints it.
func TestCreatePrintsNothing(t *testing.T) {
	c := newCLI(t)
	t.Cleanup(func() { _ = c.command("delete", "quiet").Run() })

	for _, name := range []string{"a new namespace", "a running namespace"} {
		t.Run(name, func(t *testing.T) {
			c := c.with(t)

			if out, stderr, code := c.runWithStderr("create", "quiet"); code != 0 || out != "" ||
				stderr != "" {
				t.Errorf("create exited %d with stdout %q and stderr %q, want 0 and nothing",
					code, out, stderr)
			}

			if out := c.get("quiet"); !strings.Contains(out, `"name": "quiet"`) {
				t.Errorf("get after create printed %q", out)
			}
		})
	}
}

// TestCreateReplace checks that create keeps a running namespace as it is, and that --replace
// creates it afresh, with a new helper and no routes, whether or not it's running.
func TestCreateReplace(t *testing.T) {
	c := newCLI(t)

	tests := []struct {
		name    string
		running bool
		args    []string
		routes  int
		samePID bool
	}{
		{"a running namespace", true, nil, 1, true},
		{"a running namespace with --replace", true, []string{"--replace"}, 0, false},
		{"a missing namespace with --replace", false, []string{"--replace"}, 0, false},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			c := c.with(t)

			before := 0
			if test.running {
				before = helperPID(t, c.namespace("replaced", "to-host"))
			}

			t.Cleanup(func() { _ = c.command("delete", "replaced").Run() })

			args := append([]string{"create", "replaced"}, test.args...)

			if out, code := c.run(args...); code != 0 || out != "" {
				t.Fatalf("create %q exited %d with %q, want 0 and nothing", test.args, code, out)
			}

			out := c.get("replaced")

			if routes := runningRoutes(t, out); len(routes) != test.routes {
				t.Errorf("create %q left routes %v, want %d", test.args, routes, test.routes)
			}

			if after := helperPID(t, out); (after == before) != test.samePID {
				t.Errorf("create %q left the helper's pid %d, was %d", test.args, after, before)
			}
		})
	}
}

// TestConcurrentReplace checks that creates of one name with --replace at once, with different
// MTUs, all succeed, each replacing the namespace the one before created.
func TestConcurrentReplace(t *testing.T) {
	c := newCLI(t)
	t.Cleanup(func() { _ = c.command("delete", "replaced").Run() })

	var wg sync.WaitGroup

	for i := range 5 {
		wg.Go(func() {
			mtu := strconv.Itoa(1400 + i)

			if out, code := c.run("create", "replaced", "--replace", "--mtu", mtu); code != 0 {
				t.Errorf("create --replace --mtu %s exited %d with %q", mtu, code, out)
			}
		})
	}

	wg.Wait()

	if pid := helperPID(t, c.get("replaced")); pid == 0 {
		t.Error("no namespace is running after the replacements")
	}
}

// helperPID is the pid of the helper of the namespace that get printed as `out`.
func helperPID(tb testing.TB, out string) int {
	tb.Helper()

	var namespace api.Namespace
	if err := json.Unmarshal([]byte(out), &namespace); err != nil || namespace.Status == nil {
		tb.Fatalf("get printed %q", out)
	}

	return namespace.Status.PID
}
