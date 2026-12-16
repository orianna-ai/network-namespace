//go:build darwin

package e2e

import (
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// These tests run on macOS, where a namespace is a loopback alias of its own and a library exec
// loads into each command. They need lo0 aliases, as sudo scripts/macos-loopback-aliases.sh adds,
// and the Xcode Command Line Tools. CI's Macs run with System Integrity Protection off, so these
// tests can't show what it strips.

// nodeServer serves the namespace's name on port 3000, on every address, as listen(3000) does.
const nodeServer = `require("http").createServer((q, s) => s.end(process.env.NETWORK_NAMESPACE))` +
	`.listen(3000)`

// pythonServer serves the namespace's name on port 3000, on every address, with http.server's
// handler. It isn't python3 -m http.server, whose server looks up its address by name, which
// takes over a minute where mDNS doesn't answer for it, as on CI's Macs.
const pythonServer = `import http.server, os, socketserver
class H(http.server.BaseHTTPRequestHandler):
    def do_GET(self):
        self.send_response(200); self.end_headers()
        self.wfile.write(os.environ["NETWORK_NAMESPACE"].encode())
    def log_message(self, *args): pass
socketserver.TCPServer.allow_reuse_address = True
socketserver.TCPServer(("", 3000), H).serve_forever()`

// goServer serves the namespace's name on port 3000, on every address.
const goServer = `package main

import (
	"net/http"
	"os"
)

func main() {
	http.ListenAndServe(":3000", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Write([]byte(os.Getenv("NETWORK_NAMESPACE")))
	}))
}
`

// pythonFetch prints what localhost:3000 serves.
const pythonFetch = `import urllib.request
print(urllib.request.urlopen("http://localhost:3000/").read().decode())`

// nodeFetch prints what localhost:3000 serves.
const nodeFetch = `fetch("http://localhost:3000/").then(r => r.text()).then(console.log)`

// goFetch prints what localhost:3000 serves.
const goFetch = `package main

import (
	"fmt"
	"io"
	"net/http"
	"os"
)

func main() {
	response, err := http.Get("http://localhost:3000/")
	if err != nil {
		fmt.Println(err)
		os.Exit(1)
	}

	body, _ := io.ReadAll(response.Body)
	fmt.Println(string(body))
}
`

// devServer is a way to run a server on port 3000 in a namespace.
type devServer struct {
	// name names the way.
	name string

	// needs are the programs it needs.
	needs []string

	// command is the command that runs it in the folder `dir`, which it may write to first.
	command func(t *testing.T, dir string) []string
}

// TestMacOSSamePort checks that a server on port 3000 runs in each of two namespaces, that each
// is reached from the host on its own port, that localhost:3000 inside each reaches its own, and
// that nothing listens on port 3000 on the host.
func TestMacOSSamePort(t *testing.T) {
	servers := []devServer{
		{name: "python", needs: []string{"python3"}, command: fixed("python3", "-c", pythonServer)},
		{
			name:    "python through sh -c",
			needs:   []string{"python3"},
			command: fixed("/bin/sh", "-c", `exec python3 -c "$0"`, pythonServer),
		},
		{name: "node", needs: []string{"node"}, command: fixed("node", "-e", nodeServer)},
		{
			name:    "node through sh -c",
			needs:   []string{"node"},
			command: fixed("/bin/sh", "-c", `node -e "$0"`, nodeServer),
		},
		{name: "node through npm run", needs: []string{"node", "npm"}, command: npmServer},
		{name: "a #!/usr/bin/env node script", needs: []string{"node"}, command: envScript},
		{name: "go", needs: []string{"go"}, command: goBinary},
	}

	for _, server := range servers {
		t.Run(server.name, func(t *testing.T) {
			needs(t, server.needs...)

			c := newCLI(t)

			for _, name := range []string{"a", "b"} {
				port := freePort(t)
				c.namespace(name, fromHost(port, 3000))

				dir := t.TempDir()
				c.startIn(dir, append([]string{"exec", name, "--"}, server.command(t, dir)...)...)
				waitFor(t, "http://127.0.0.1:"+strconv.Itoa(port), name)
			}

			if got, err := get("http://127.0.0.1:3000"); err == nil && got != "" {
				t.Errorf("port 3000 on the host answered %q: a namespace's port leaked", got)
			}

			for _, name := range []string{"a", "b"} {
				c.expectInside(name, name)
			}
		})
	}
}

// TestMacOSExecExitCodes checks that exec exits as its command does, or says why it didn't
// start.
func TestMacOSExecExitCodes(t *testing.T) {
	c := newCLI(t)
	c.namespace("codes")

	notExecutable := filepath.Join(t.TempDir(), "script")
	if err := os.WriteFile(notExecutable, []byte("#!/bin/sh\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name    string
		command []string
		want    int
	}{
		{name: "true", command: []string{"true"}, want: 0},
		{name: "false", command: []string{"false"}, want: 1},
		{name: "sh exit", command: []string{"sh", "-c", "exit 7"}, want: 7},
		{name: "the child of sh -c", command: []string{"sh", "-c", "sh -c 'exit 9'"}, want: 9},
		{name: "not found", command: []string{"no-such-command"}, want: 127},
		{name: "not executable", command: []string{notExecutable}, want: 126},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			args := append([]string{"exec", "codes", "--"}, test.command...)
			if _, code := c.with(t).run(args...); code != test.want {
				t.Errorf("%v exited %d, want %d", test.command, code, test.want)
			}
		})
	}
}

// TestMacOSToHost checks that localhost inside reaches a port on the host only with a route to
// the host that allows it.
func TestMacOSToHost(t *testing.T) {
	needs(t, "python3")

	c := newCLI(t)
	c.namespace("host")

	port := listenOnHost(t, "host")
	connect := fmt.Sprintf(`import socket
try:
    print(socket.create_connection(("localhost", %d), timeout=2).recv(16).decode())
except OSError:
    print("refused")`, port)

	tests := []struct {
		name  string
		route string
		want  string
	}{
		{name: "no route", want: "refused"},
		{name: "to the host", route: "to-host", want: "host"},
		{name: "to another port", route: "to-host --internal-port 1", want: "refused"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			c := c.with(t)
			c.run("route", "host", "--remove", "host")

			if test.route != "" {
				if _, code := c.route("host", test.route+" --name host"); code != 0 {
					t.Fatalf("route %s exited %d", test.route, code)
				}
			}

			out, _ := c.run("exec", "host", "--", "python3", "-c", connect)
			if got := strings.TrimSpace(out); got != test.want {
				t.Errorf("got %q, want %q", got, test.want)
			}
		})
	}
}

// TestMacOSDeleteEndsCommands checks that delete ends the commands in the namespace, also one
// started through sh -c.
func TestMacOSDeleteEndsCommands(t *testing.T) {
	c := newCLI(t)
	c.namespace("end")

	command := c.startIn(t.TempDir(), "exec", "end", "--", "sh", "-c", "sleep 60")

	exited := make(chan struct{})

	go func() {
		_ = command.Wait()

		close(exited)
	}()

	time.Sleep(time.Second)

	if _, code := c.run("delete", "end"); code != 0 {
		t.Fatalf("delete exited %d", code)
	}

	select {
	case <-exited:
	case <-time.After(10 * time.Second):
		t.Error("the command still runs after delete")
	}
}

// TestMacOSListeningPorts checks that get lists the ports commands listen on inside.
func TestMacOSListeningPorts(t *testing.T) {
	needs(t, "python3")

	c := newCLI(t)
	port := freePort(t)
	c.namespace("ports", fromHost(port, 3000))
	c.startIn(t.TempDir(), "exec", "ports", "--", "python3", "-c", pythonServer)
	waitFor(t, "http://127.0.0.1:"+strconv.Itoa(port), "ports")

	out, _ := c.run("get", "ports")
	if got := listeningPorts(t, out); len(got) != 1 || got[0] != 3000 {
		t.Errorf("get lists %v, want [3000]", got)
	}
}

// TestMacOSToDocker checks that a route to Docker serves the Docker API inside at DOCKER_HOST,
// passing requests to the daemon.
func TestMacOSToDocker(t *testing.T) {
	needs(t, "python3")

	c := newCLI(t)
	socket := fakeDocker(t)
	c.namespace("docker", "to-docker --docker-host unix://"+socket)

	ping := `import os, urllib.request
host = os.environ["DOCKER_HOST"].replace("tcp://", "http://")
print(urllib.request.urlopen(host + "/_ping").read().decode())`

	out, code := c.run("exec", "docker", "--", "python3", "-c", ping)
	if got := strings.TrimSpace(out); code != 0 || got != "OK" {
		t.Errorf("pinging Docker inside printed %q and exited %d, want OK", got, code)
	}
}

// fakeDocker serves a Docker API that answers /_ping, on a Unix socket, until the test ends, and
// returns the socket's path.
func fakeDocker(t *testing.T) string {
	t.Helper()

	dir, err := os.MkdirTemp("/tmp", "docker")
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = os.RemoveAll(dir) })

	socket := filepath.Join(dir, "docker.sock")

	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}

	server := &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasSuffix(r.URL.Path, "/_ping") {
				_, _ = w.Write([]byte("OK"))
				return
			}

			http.NotFound(w, r)
		}),
		ReadHeaderTimeout: 10 * time.Second,
	}

	go func() { _ = server.Serve(listener) }()

	t.Cleanup(func() { server.Close() })

	return socket
}

// TestMacOSRefusesBlockedDomains checks that a route macOS can't carry, to the internet blocking
// domains, is refused rather than ignored.
func TestMacOSRefusesBlockedDomains(t *testing.T) {
	c := newCLI(t)
	c.namespace("domains")

	_, stderr, code := c.runWithStderr("route", "domains", "to-internet", "--blocked-domain",
		"example.com")
	if code == 0 || !strings.Contains(stderr, "blocked_domains isn't supported on macOS") {
		t.Errorf("a route blocking domains exited %d: %s", code, stderr)
	}
}

// startIn starts the binary with `args` in the folder `dir`, and kills it when the test ends.
func (c cli) startIn(dir string, args ...string) *exec.Cmd {
	c.t.Helper()

	command := c.command(args...)
	command.Dir = dir

	if err := command.Start(); err != nil {
		c.t.Fatal(err)
	}

	c.t.Cleanup(func() {
		_ = command.Process.Kill()
		_ = command.Wait()
	})

	return command
}

// expectInside checks that localhost:3000 answers `want` inside `name`, from Python, from Node
// through sh -c and from Go, whichever are installed.
func (c cli) expectInside(name, want string) {
	c.t.Helper()

	var commands [][]string

	if _, err := exec.LookPath("python3"); err == nil {
		commands = append(commands, []string{"python3", "-c", pythonFetch})
	}

	if _, err := exec.LookPath("node"); err == nil {
		commands = append(commands, []string{"/bin/sh", "-c", `node -e "$0"`, nodeFetch})
	}

	if _, err := exec.LookPath("go"); err == nil {
		commands = append(commands, []string{goClient(c.t)})
	}

	for _, command := range commands {
		out, code := c.run(append([]string{"exec", name, "--"}, command...)...)
		if got := strings.TrimSpace(out); code != 0 || got != want {
			c.t.Errorf("inside %s, %v printed %q and exited %d, want %q", name, command, got, code,
				want)
		}
	}
}

// fixed is a server's command that doesn't need its folder.
func fixed(command ...string) func(*testing.T, string) []string {
	return func(*testing.T, string) []string { return command }
}

// npmServer is an npm project in `dir` whose dev script runs nodeServer, run with npm run dev,
// which runs it through sh -c.
func npmServer(t *testing.T, dir string) []string {
	t.Helper()

	write(t, filepath.Join(dir, "server.js"), nodeServer)
	write(t, filepath.Join(dir, "package.json"),
		`{"name": "dev", "version": "1.0.0", "scripts": {"dev": "node server.js"}}`)

	return []string{"npm", "run", "dev"}
}

// envScript is a script in `dir` that runs nodeServer through #!/usr/bin/env node, as the scripts
// in node_modules/.bin do.
func envScript(t *testing.T, dir string) []string {
	t.Helper()

	script := filepath.Join(dir, "serve")
	write(t, script, "#!/usr/bin/env node\n"+nodeServer)

	if err := os.Chmod(script, 0o700); err != nil {
		t.Fatal(err)
	}

	return []string{script}
}

// goBinary builds goServer in `dir`, and runs it.
func goBinary(t *testing.T, dir string) []string {
	t.Helper()

	binary, err := buildGo(dir, goServer)
	if err != nil {
		t.Fatal(err)
	}

	return []string{binary}
}

var (
	goClientOnce sync.Once
	goClientPath string
	goClientErr  error
)

// goClient builds goFetch, once for every test, and returns its path.
func goClient(t *testing.T) string {
	t.Helper()

	goClientOnce.Do(func() {
		dir, err := os.MkdirTemp("", "network-namespace-go-client")
		if err != nil {
			goClientErr = err
			return
		}

		goClientPath, goClientErr = buildGo(dir, goFetch)
	})

	if goClientErr != nil {
		t.Fatal(goClientErr)
	}

	return goClientPath
}

// buildGo builds the Go program `source` in `dir`, and returns the binary's path.
func buildGo(dir, source string) (string, error) {
	if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte(source), 0o600); err != nil {
		return "", err
	}

	goMod := []byte("module program\n")
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), goMod, 0o600); err != nil {
		return "", err
	}

	binary := filepath.Join(dir, "program")
	build := exec.Command("go", "build", "-o", binary, ".")
	build.Dir = dir

	if out, err := build.CombinedOutput(); err != nil {
		return "", fmt.Errorf("build %s: %w: %s", dir, err, out)
	}

	return binary, nil
}

// write writes `data` to the file at `path`.
func write(t *testing.T, path, data string) {
	t.Helper()

	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
}
