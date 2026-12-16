//go:build linux || darwin

package e2e

import (
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

var (
	buildOnce sync.Once
	binary    string
	buildErr  error
)

// cli runs the binary with a home directory of its own, so tests don't see each other's
// namespaces.
type cli struct {
	t    *testing.T
	bin  string
	home string
	env  []string
}

// newCLI builds the binary, once for every test, and skips the test if it can't create a
// namespace here.
func newCLI(t *testing.T) cli {
	t.Helper()

	buildOnce.Do(func() {
		dir, err := os.MkdirTemp("", "network-namespace-test")
		if err != nil {
			buildErr = err
			return
		}

		binary = filepath.Join(dir, "network-namespace")
		command := exec.Command("go", "build", "-o", binary, "..")

		command.Env = append(os.Environ(), "CGO_ENABLED=0")

		if out, err := command.CombinedOutput(); err != nil {
			buildErr = fmt.Errorf("%w: %s", err, out)
		}
	})

	if buildErr != nil {
		t.Fatal(buildErr)
	}

	home := t.TempDir()
	c := cli{t: t, bin: binary, home: home, env: append(os.Environ(), "HOME="+home)}

	probe := c.command("create", "probe")
	if out, err := probe.CombinedOutput(); err != nil {
		t.Skipf("can't create namespaces here: %v: %s", err, out)
	}

	_ = c.command("delete", "probe").Run()

	return c
}

// with is `c` reporting to `t`, such as a subtest's.
func (c cli) with(t *testing.T) cli {
	t.Helper()

	c.t = t

	return c
}

// command is the binary run with `args` in the test's home directory.
func (c cli) command(args ...string) *exec.Cmd {
	command := exec.Command(c.bin, args...)
	command.Env = c.env

	return command
}

// run runs the binary and returns its stdout and exit code, logging its stderr if it fails.
func (c cli) run(args ...string) (string, int) {
	c.t.Helper()

	out, _, code := c.runWithStderr(args...)

	return out, code
}

// runWithStderr runs the binary and returns its stdout, stderr and exit code.
func (c cli) runWithStderr(args ...string) (string, string, int) {
	c.t.Helper()

	command := c.command(args...)

	var stderr strings.Builder

	command.Stderr = &stderr

	out, err := command.Output()
	if err != nil && command.ProcessState == nil {
		c.t.Fatalf("%v: %v", args, err)
	}

	if code := command.ProcessState.ExitCode(); code != 0 {
		c.t.Logf("%v exited %d: %s", args, code, stderr.String())
	}

	return string(out), stderr.String(), command.ProcessState.ExitCode()
}

// namespace creates the namespace `name`, adds each of `routes` to it, deletes it when the test
// ends, and returns it as it prints last.
func (c cli) namespace(name string, routes ...string) string {
	c.t.Helper()

	out, code := c.run("create", name)
	if code != 0 {
		c.t.Fatalf("create %s exited %d", name, code)
	}

	c.t.Cleanup(func() { _ = c.command("delete", name).Run() })

	for _, route := range routes {
		if out, code = c.route(name, route); code != 0 {
			c.t.Fatalf("route %s %s exited %d", name, route, code)
		}
	}

	return out
}

// route runs route for the namespace `name` with `route`, its kind and flags, and returns its
// stdout and exit code.
func (c cli) route(name, route string) (string, int) {
	c.t.Helper()

	return c.run(append([]string{"route", name}, strings.Fields(route)...)...)
}

// needs skips the test unless every one of `programs` is on PATH.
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

// listenOnHost serves `reply` to every connection on a free port on the host's localhost, and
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
			c, err := l.Accept()
			if err != nil {
				return
			}

			_, _ = c.Write([]byte(reply))
			c.Close()
		}
	}()

	return l.Addr().(*net.TCPAddr).Port
}

// fromHost is a route from the host's 127.0.0.1:`externalPort` to `internalPort` inside.
func fromHost(externalPort, internalPort int) string {
	return fmt.Sprintf(
		"from-host --external-ip 127.0.0.1 --external-port %d --internal-port %d",
		externalPort,
		internalPort,
	)
}

// listeningPorts returns the ports commands listen on in a namespace as get prints it.
func listeningPorts(t *testing.T, out string) []int {
	t.Helper()

	var namespace struct {
		Status struct {
			ListeningPorts []int `json:"listening_ports"`
		} `json:"status"`
	}

	if err := json.Unmarshal([]byte(out), &namespace); err != nil {
		t.Fatalf("%v: %s", err, out)
	}

	return namespace.Status.ListeningPorts
}

// get is the body `url` answers with, fetched with curl.
func get(url string) (string, error) {
	out, err := exec.Command("curl", "-s", "-m", "2", url).Output()

	return string(out), err
}

// waitFor fails the test unless `url` answers with `want` within 10 seconds.
func waitFor(t *testing.T, url, want string) {
	t.Helper()

	done := func() bool {
		got, _ := get(url)
		return got == want
	}

	if !eventually(done, 10*time.Second) {
		got, _ := get(url)
		t.Fatalf("GET %s = %q, want %q", url, got, want)
	}
}

// eventually reports whether `done` returns true within `timeout`.
func eventually(done func() bool, timeout time.Duration) bool {
	for deadline := time.Now().Add(timeout); time.Now().Before(deadline); {
		if done() {
			return true
		}

		time.Sleep(100 * time.Millisecond)
	}

	return false
}
