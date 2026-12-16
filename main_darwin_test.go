package main

import (
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/orianna-ai/network-namespace/internal/api"
	"github.com/orianna-ai/network-namespace/internal/loopback"
)

// These tests run the real binary on macOS. They need lo0 aliases besides 127.0.0.1, one for each
// namespace, which `sudo ifconfig lo0 alias 127.0.0.2 up` adds, and a C compiler for the shim.

// nodeServer serves the namespace's name on port 3000, on every address, as `listen(3000)` does.
const nodeServer = `require("http").createServer((q, s) => s.end(process.env.NETWORK_NAMESPACE))` +
	`.listen(3000)`

// nodeFetch prints what localhost:3000 serves.
const nodeFetch = `fetch("http://localhost:3000/").then(r => r.text()).then(console.log)`

// pythonFetch prints what localhost:3000 serves, from the file a Python server serves.
const pythonFetch = `import urllib.request
print(urllib.request.urlopen("http://localhost:3000/name.txt").read().decode())`

// goServer serves the namespace's name on port 3000.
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

// goFetch prints what localhost:3000 serves, at the path its first argument names.
const goFetch = `package main

import (
	"fmt"
	"io"
	"net/http"
	"os"
)

func main() {
	response, err := http.Get("http://localhost:3000" + os.Args[1])
	if err != nil {
		fmt.Println(err)
		os.Exit(1)
	}

	body, _ := io.ReadAll(response.Body)
	fmt.Println(string(body))
}
`

// server is a way to run a dev server on port 3000 in a namespace.
type server struct {
	// name names the way.
	name string

	// needs are the programs it needs.
	needs []string

	// command runs it in the namespace's folder of files `dir`.
	command func(t *testing.T, dir string) []string

	// path is the path it serves the namespace's name on.
	path string
}

// pythonServer serves the files in the current folder on port 3000, on every address, with
// http.server's handler. It isn't python3 -m http.server, whose server looks up the address it
// binds by name, which takes over a minute where mDNS doesn't answer, as on CI's Macs.
var pythonServer = []string{"python3", "-c", `import http.server, socketserver
socketserver.ThreadingTCPServer.allow_reuse_address = True
handler = http.server.SimpleHTTPRequestHandler
socketserver.ThreadingTCPServer(("", 3000), handler).serve_forever()`}

// TestSamePortInTwoNamespaces checks that a server on port 3000 runs in each of two namespaces, is
// reached from the host on each namespace's own port, and is what localhost:3000 reaches inside.
func TestSamePortInTwoNamespaces(t *testing.T) {
	servers := []server{
		{
			name:  "python http.server handler",
			needs: []string{"python3"},
			command: func(*testing.T, string) []string {
				return pythonServer
			},
			path: "/name.txt",
		},
		{
			name:  "python through sh -c",
			needs: []string{"python3"},
			command: func(*testing.T, string) []string {
				return []string{"sh", "-c", `exec python3 -c "$0"`, pythonServer[2]}
			},
			path: "/name.txt",
		},
		{
			name:  "node",
			needs: []string{"node"},
			command: func(*testing.T, string) []string {
				return []string{"node", "-e", nodeServer}
			},
			path: "/",
		},
		{
			name:  "node through sh -c",
			needs: []string{"node"},
			command: func(*testing.T, string) []string {
				return []string{"/bin/sh", "-c", "node -e '" + nodeServer + "'"}
			},
			path: "/",
		},
		{
			name:    "node through npm run",
			needs:   []string{"node", "npm"},
			command: npmServer,
			path:    "/",
		},
		{
			name:    "node through an #!/usr/bin/env script",
			needs:   []string{"node"},
			command: envScriptServer,
			path:    "/",
		},
		{
			name:    "go",
			needs:   []string{"go"},
			command: goBuild,
			path:    "/",
		},
	}

	for _, s := range servers {
		t.Run(s.name, func(t *testing.T) {
			needs(t, s.needs...)

			c := newCLI(t)

			for _, name := range []string{"a", "b"} {
				dir := filesFor(t, name)
				port := freePort(t)

				c.create(name, "from-host", "--internal-port", "3000", "--external-port",
					strconv.Itoa(port))
				c.start(dir, append([]string{"exec", name, "--"}, s.command(t, dir)...)...)
				c.waitFor(fmt.Sprintf("http://127.0.0.1:%d%s", port, s.path), name)
			}

			if got, err := httpGet("http://127.0.0.1:3000" + s.path); err == nil {
				t.Errorf("port 3000 on the host answered %q: a namespace's port leaked", got)
			}

			for _, name := range []string{"a", "b"} {
				c.expectInside(name, s.path, name)
			}
		})
	}
}

// TestExecExitCodes checks that exec exits as its command does, or says why it didn't start.
func TestExecExitCodes(t *testing.T) {
	c := newCLI(t)
	c.create("codes")

	notExecutable := filepath.Join(t.TempDir(), "script")
	if err := os.WriteFile(notExecutable, []byte("#!/bin/sh\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name    string
		command []string
		want    int
	}{
		{name: "true", command: []string{"exec", "codes", "--", "true"}, want: 0},
		{name: "false", command: []string{"exec", "codes", "--", "false"}, want: 1},
		{name: "sh exit", command: []string{"exec", "codes", "--", "sh", "-c", "exit 7"}, want: 7},
		{
			name:    "child of sh -c",
			command: []string{"exec", "codes", "--", "sh", "-c", "sh -c 'exit 9'"},
			want:    9,
		},
		{name: "not found", command: []string{"exec", "codes", "--", "no-such-command"}, want: 127},
		{
			name:    "not executable",
			command: []string{"exec", "codes", "--", notExecutable},
			want:    126,
		},
		{name: "no namespace", command: []string{"exec", "missing", "--", "true"}, want: 125},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if _, code := c.run(test.command...); code != test.want {
				t.Errorf("%v exited %d, want %d", test.command, code, test.want)
			}
		})
	}
}

// TestShimStaysThroughShells checks that commands started through shells and env, which System
// Integrity Protection strips DYLD_INSERT_LIBRARIES from, are still in the namespace.
func TestShimStaysThroughShells(t *testing.T) {
	needs(t, "python3")

	c := newCLI(t)
	c.create("shells")

	probe := `import os; print(os.environ.get("DYLD_INSERT_LIBRARIES", "") != "")`

	tests := []struct {
		name    string
		command []string
	}{
		{name: "direct", command: []string{"python3", "-c", probe}},
		{name: "sh -c", command: []string{"sh", "-c", "python3 -c '" + probe + "'"}},
		{name: "bash -lc", command: []string{"bash", "-lc", "python3 -c '" + probe + "'"}},
		{name: "zsh -c", command: []string{"zsh", "-c", "python3 -c '" + probe + "'"}},
		{
			name:    "nested sh -c",
			command: []string{"sh", "-c", `sh -c 'python3 -c "$0"' '` + probe + `'`},
		},
		{name: "env", command: []string{"/usr/bin/env", "A=1", "python3", "-c", probe}},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			out, code := c.run(append([]string{"exec", "shells", "--"}, test.command...)...)
			if code != 0 || strings.TrimSpace(out) != "True" {
				t.Errorf("%v printed %q and exited %d, want True", test.command, out, code)
			}
		})
	}
}

// TestProtectedProgramsRunWithoutShim checks the limit the README documents: a program System
// Integrity Protection covers, such as /usr/bin/curl, doesn't load the shim, so localhost in it is
// the host's, not the namespace's.
func TestProtectedProgramsRunWithoutShim(t *testing.T) {
	needs(t, "python3")

	status, _ := exec.Command("csrutil", "status").Output()
	if !strings.Contains(string(status), "enabled") {
		t.Skipf("System Integrity Protection is off: %s", status)
	}

	c := newCLI(t)
	port := freePort(t)
	c.create("sip", "from-host", "--internal-port", "3000", "--external-port", strconv.Itoa(port))
	c.start(filesFor(t, "sip"), append([]string{"exec", "sip", "--"}, pythonServer...)...)
	c.waitFor(fmt.Sprintf("http://127.0.0.1:%d/name.txt", port), "sip")

	tests := []struct {
		name    string
		command []string
	}{
		{name: "directly", command: []string{"/usr/bin/curl", "-sf", "-m", "2", "localhost:3000"}},
		{
			name:    "through sh -c",
			command: []string{"sh", "-c", "/usr/bin/curl -sf -m 2 localhost:3000"},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			out, code := c.run(append([]string{"exec", "sip", "--"}, test.command...)...)
			if code == 0 {
				t.Errorf("%v reached the namespace's server, %q: SIP no longer strips the shim",
					test.command, out)
			}
		})
	}
}

// TestToHost checks that localhost reaches a port on the host only with a route to the host.
func TestToHost(t *testing.T) {
	needs(t, "python3")

	c := newCLI(t)
	c.create("host")

	port := listenOnHost(t, "host")
	connect := fmt.Sprintf(`import socket
try:
    print(socket.create_connection(("localhost", %d), timeout=2).recv(16).decode())
except OSError as e:
    print("refused")`, port)

	tests := []struct {
		name  string
		route []string
		want  string
	}{
		{name: "no route", want: "refused"},
		{name: "to-host", route: []string{"to-host"}, want: "host"},
		{
			name:  "to another port",
			route: []string{"to-host", "--internal-port", "1"},
			want:  "refused",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			c.run("route", "host", "to-host", "--remove")

			if test.route != nil {
				c.mustRun(append([]string{"route", "host"}, test.route...)...)
			}

			out, _ := c.run("exec", "host", "--", "python3", "-c", connect)
			if got := strings.TrimSpace(out); got != test.want {
				t.Errorf("got %q, want %q", got, test.want)
			}
		})
	}
}

// TestSocketNames checks that commands see the addresses they asked for, not the namespace's.
func TestSocketNames(t *testing.T) {
	needs(t, "python3")

	c := newCLI(t)
	c.create("names")

	tests := []struct {
		name string
		code string
		want string
	}{
		{
			name: "bound to localhost",
			code: `import socket
s = socket.socket(); s.bind(("127.0.0.1", 0)); print(s.getsockname()[0])`,
			want: "127.0.0.1",
		},
		{
			name: "bound to every address",
			code: `import socket
s = socket.socket(); s.bind(("0.0.0.0", 0)); print(s.getsockname()[0])`,
			want: "0.0.0.0",
		},
		{
			name: "peer of a connection to itself",
			code: `import socket
s = socket.socket(); s.bind(("127.0.0.1", 0)); s.listen()
c = socket.create_connection(("127.0.0.1", s.getsockname()[1]))
print(c.getpeername()[0], s.accept()[1][0])`,
			want: "127.0.0.1 127.0.0.1",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			out, _ := c.run("exec", "names", "--", "python3", "-c", test.code)
			if got := strings.TrimSpace(out); got != test.want {
				t.Errorf("got %q, want %q", got, test.want)
			}
		})
	}
}

// TestDeleteEndsCommands checks that delete ends the commands in the namespace.
func TestDeleteEndsCommands(t *testing.T) {
	needs(t, "python3")

	c := newCLI(t)
	port := freePort(t)
	c.create("end", "from-host", "--internal-port", "3000", "--external-port", strconv.Itoa(port))

	dir := filesFor(t, "end")
	server := c.start(dir, "exec", "end", "--", "sh", "-c", `python3 -c "$0"`, pythonServer[2])

	c.waitFor(fmt.Sprintf("http://127.0.0.1:%d/name.txt", port), "end")

	c.mustRun("delete", "end")

	exited := make(chan struct{})

	go func() { _ = server.Wait(); close(exited) }()

	select {
	case <-exited:
	case <-time.After(10 * time.Second):
		t.Error("the command still runs after delete")
	}
}

// TestGetListeningPorts checks that get lists the ports commands listen on inside.
func TestGetListeningPorts(t *testing.T) {
	needs(t, "python3")

	c := newCLI(t)
	port := freePort(t)
	c.create("ports", "from-host", "--internal-port", "3000", "--external-port", strconv.Itoa(port))
	c.start(filesFor(t, "ports"), append([]string{"exec", "ports", "--"}, pythonServer...)...)
	c.waitFor(fmt.Sprintf("http://127.0.0.1:%d/name.txt", port), "ports")

	out := c.mustRun("get", "ports")

	var namespace api.Namespace
	if err := json.Unmarshal([]byte(out), &namespace); err != nil {
		t.Fatal(err)
	}

	if got := namespace.Status.ListeningPorts; len(got) != 1 || got[0] != 3000 {
		t.Errorf("listening ports %v, want [3000]", got)
	}
}

// npmServer is an npm project whose dev script runs nodeServer, run with npm run dev.
func npmServer(t *testing.T, dir string) []string {
	t.Helper()

	write(t, filepath.Join(dir, "server.js"), nodeServer)
	write(t, filepath.Join(dir, "package.json"),
		`{"name": "dev", "version": "1.0.0", "scripts": {"dev": "node server.js"}}`)

	return []string{"npm", "run", "dev"}
}

// envScriptServer is a script that runs nodeServer through #!/usr/bin/env node, as the scripts in
// node_modules/.bin do.
func envScriptServer(t *testing.T, dir string) []string {
	t.Helper()

	script := filepath.Join(dir, "serve")
	write(t, script, "#!/usr/bin/env node\n"+nodeServer)

	if err := os.Chmod(script, 0o700); err != nil {
		t.Fatal(err)
	}

	return []string{script}
}

// goBuild builds goServer, and runs it.
func goBuild(t *testing.T, dir string) []string {
	t.Helper()

	binary, err := buildGo(t.TempDir(), goServer)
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

// goClient builds goFetch, once, and returns its path.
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

// filesFor is a folder that holds name.txt, which says `name`.
func filesFor(t *testing.T, name string) string {
	t.Helper()

	dir := t.TempDir()
	write(t, filepath.Join(dir, "name.txt"), name)

	return dir
}

// write writes `data` to the file at `path`.
func write(t *testing.T, path, data string) {
	t.Helper()

	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
}

var (
	buildOnce sync.Once
	binary    string
	buildErr  error
)

// cli runs the binary with a home of its own.
type cli struct {
	// t is the test.
	t *testing.T

	// home is the binary's home directory.
	home string

	// env is the binary's environment.
	env []string
}

// newCLI builds the binary, once, and returns a cli in a new home directory. It skips the test
// unless lo0 has an alias for two namespaces.
func newCLI(t *testing.T) cli {
	t.Helper()

	if aliases, err := loopback.Aliases(); err != nil || len(aliases) < 2 {
		t.Skipf("needs two lo0 aliases, as sudo ifconfig lo0 alias 127.0.0.2 up adds: %v", err)
	}

	buildOnce.Do(func() {
		dir, err := os.MkdirTemp("", "network-namespace-test")
		if err != nil {
			buildErr = err
			return
		}

		binary = filepath.Join(dir, "network-namespace")

		build := exec.Command("go", "build", "-o", binary, ".")
		if out, err := build.CombinedOutput(); err != nil {
			buildErr = fmt.Errorf("%w: %s", err, out)
		}
	})

	if buildErr != nil {
		t.Fatal(buildErr)
	}

	home := t.TempDir()
	c := cli{t: t, home: home, env: append(os.Environ(), "HOME="+home)}

	t.Cleanup(c.deleteAll)

	return c
}

// command is the binary run with `args`.
func (c cli) command(args ...string) *exec.Cmd {
	command := exec.Command(binary, args...)
	command.Env = c.env

	return command
}

// run runs the binary and returns its stdout and exit code, logging its stderr.
func (c cli) run(args ...string) (string, int) {
	c.t.Helper()

	var stderr strings.Builder

	command := c.command(args...)
	command.Stderr = &stderr

	out, _ := command.Output()

	if stderr.Len() > 0 {
		c.t.Logf("%v: %s", args, stderr.String())
	}

	return string(out), command.ProcessState.ExitCode()
}

// mustRun runs the binary and fails the test unless it exits 0.
func (c cli) mustRun(args ...string) string {
	c.t.Helper()

	out, code := c.run(args...)
	if code != 0 {
		c.t.Fatalf("%v exited %d", args, code)
	}

	return out
}

// create creates the namespace `name`, with the route `route` if given.
func (c cli) create(name string, route ...string) {
	c.t.Helper()

	c.mustRun("create", name)

	if len(route) > 0 {
		c.mustRun(append([]string{"route", name}, route...)...)
	}
}

// start starts the binary with `args` in `dir`, and kills it when the test ends.
func (c cli) start(dir string, args ...string) *exec.Cmd {
	c.t.Helper()

	command := c.command(args...)
	command.Dir = dir
	command.Stdout, command.Stderr = os.Stderr, os.Stderr

	if err := command.Start(); err != nil {
		c.t.Fatal(err)
	}

	c.t.Cleanup(func() { _ = command.Process.Kill() })

	return command
}

// expectInside checks that localhost:3000`path` answers `want` inside `name`, from Python and
// from Node through sh -c, whichever is installed.
func (c cli) expectInside(name, path, want string) {
	c.t.Helper()

	var commands [][]string

	if _, err := exec.LookPath("python3"); err == nil {
		fetch := strings.Replace(pythonFetch, "/name.txt", path, 1)
		commands = append(commands, []string{"python3", "-c", fetch})
	}

	if _, err := exec.LookPath("node"); err == nil {
		fetch := strings.Replace(nodeFetch, "3000/", "3000"+path, 1)
		commands = append(commands, []string{"sh", "-c", "node -e '" + fetch + "'"})
	}

	if _, err := exec.LookPath("go"); err == nil {
		commands = append(commands, []string{goClient(c.t), path})
	}

	for _, command := range commands {
		out, code := c.run(append([]string{"exec", name, "--"}, command...)...)
		if got := strings.TrimSpace(out); code != 0 || got != want {
			c.t.Errorf("inside %s, %v printed %q and exited %d, want %q", name, command, got,
				code, want)
		}
	}
}

// deleteAll deletes every namespace the test created.
func (c cli) deleteAll() {
	entries, _ := os.ReadDir(filepath.Join(c.home, ".network-namespace", "namespace"))

	for _, entry := range entries {
		_ = c.command("delete", entry.Name()).Run()
	}
}

// needs skips the test unless `programs` are installed.
func needs(t *testing.T, programs ...string) {
	t.Helper()

	for _, program := range programs {
		if _, err := exec.LookPath(program); err != nil {
			t.Skipf("needs %s", program)
		}
	}
}

// freePort is a TCP port on the host's localhost that nothing listens on.
func freePort(t *testing.T) int {
	t.Helper()

	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()

	return l.Addr().(*net.TCPAddr).Port
}

// listenOnHost writes `reply` to every connection on a free port on the host's localhost, and
// returns the port.
func listenOnHost(t *testing.T, reply string) int {
	t.Helper()

	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { l.Close() })

	go func() {
		for {
			conn, err := l.Accept()
			if err != nil {
				return
			}

			_, _ = conn.Write([]byte(reply))
			conn.Close()
		}
	}()

	return l.Addr().(*net.TCPAddr).Port
}

// httpGet returns what `url` serves.
func httpGet(url string) (string, error) {
	out, err := exec.Command("curl", "-sf", "-m", "2", url).Output()

	return string(out), err
}

// waitFor fails the test unless `url` answers with `want` within 20 seconds, and then logs what
// listens, and the namespaces' logs.
func (c cli) waitFor(url, want string) {
	c.t.Helper()

	for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); {
		if got, _ := httpGet(url); got == want {
			return
		}

		time.Sleep(200 * time.Millisecond)
	}

	got, err := httpGet(url)
	listening, _ := exec.Command("lsof", "-nP", "-iTCP", "-sTCP:LISTEN").CombinedOutput()
	verbose, _ := exec.Command("curl", "-sv", "-m", "2", url).CombinedOutput()
	logs, _ := filepath.Glob(filepath.Join(c.home, ".network-namespace", "namespace", "*", "log"))

	for _, log := range logs {
		data, _ := os.ReadFile(log)
		c.t.Logf("%s:\n%s", log, data)
	}

	pids, _ := exec.Command("pgrep", "-f", "http.server").Output()
	for pid := range strings.FieldsSeq(string(pids)) {
		sockets, _ := exec.Command("lsof", "-nP", "-a", "-p", pid, "-i").CombinedOutput()
		stack, _ := exec.Command("sample", pid, "1").CombinedOutput()
		c.t.Logf("process %s:\n%s\n%s", pid, sockets, stack)
	}

	c.t.Fatalf("GET %s = %q, %v; want %q\n%s\n%s", url, got, err, want, verbose, listening)
}
