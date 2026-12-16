//go:build linux

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/orianna-ai/network-namespace/internal/api"
	"github.com/orianna-ai/network-namespace/internal/dockerproxy"
	"github.com/orianna-ai/network-namespace/internal/paths"
	"github.com/orianna-ai/network-namespace/internal/unixsocket"
)

// These tests run the real binary, so they need what it needs from the kernel: unprivileged user
// and network namespaces and an openable /dev/net/tun. They skip where those aren't available.

// TestSamePortInTwoNamespaces checks that two commands listen on the same port, each in its own
// namespace, reached through different host ports.
func TestSamePortInTwoNamespaces(t *testing.T) {
	c := newCLI(t)
	needs(t, "python3", "curl")

	for _, name := range []string{"a", "b"} {
		port := freePort(t)
		c.namespace(name, fromHost(port, 3000))
		c.start("exec", name, "--", "python3", "-c", serve, name)
		waitFor(t, fmt.Sprintf("http://127.0.0.1:%d", port), name)
	}

	if got, _ := get("http://127.0.0.1:3000"); got != "" {
		t.Errorf("port 3000 on the host answered %q: a namespace's port leaked", got)
	}

	out, _ := c.run("get", "a")
	if got := listeningPorts(t, out); !slices.Equal(got, []int{3000}) {
		t.Errorf("get a listens on %v, want [3000]", got)
	}
}

// TestInboundIPv6 checks that a command listening only on ::1, as a dev server bound to "localhost"
// can, is reached too.
func TestInboundIPv6(t *testing.T) {
	c := newCLI(t)
	needs(t, "python3", "curl")

	if l, err := net.Listen("tcp6", "[::1]:0"); err != nil {
		t.Skipf("no IPv6 here: %v", err)
	} else {
		l.Close()
	}

	port := freePort(t)
	ipv6Server := `type("S", (socketserver.TCPServer,), {"address_family": socket.AF_INET6})`
	serveIPv6 := strings.Replace(serve, `socketserver.TCPServer(("127.0.0.1", 3000), H)`,
		ipv6Server+`(("::1", 3000), H)`, 1)

	c.namespace("v6", fromHost(port, 3000))
	c.start("exec", "v6", "--", "python3", "-c", "import socket\n"+serveIPv6, "v6")
	waitFor(t, fmt.Sprintf("http://127.0.0.1:%d", port), "v6")
}

// TestFromHostDefaultIP checks that a from-host route that names no address listens on
// 127.0.0.1 only.
func TestFromHostDefaultIP(t *testing.T) {
	c := newCLI(t)
	out := c.namespace("local", "from-host --internal-port 3000")

	var namespace api.Namespace
	if err := json.Unmarshal([]byte(out), &namespace); err != nil {
		t.Fatal(err)
	}

	if ip := namespace.Routes[0].FromHost.ExternalIP; ip != "127.0.0.1" {
		t.Errorf("from-host listens on %q, want 127.0.0.1", ip)
	}
}

// TestStatusDir checks that status.dir is the namespace's folder, which holds its log.
func TestStatusDir(t *testing.T) {
	c := newCLI(t)

	var namespace api.Namespace
	if err := json.Unmarshal([]byte(c.namespace("dir")), &namespace); err != nil {
		t.Fatal(err)
	}

	if want := paths.NamespaceDir(c.dir(), "dir"); namespace.Status.Dir != want {
		t.Errorf("status.dir = %q, want %q", namespace.Status.Dir, want)
	}

	if _, err := os.Stat(filepath.Join(namespace.Status.Dir, "log")); err != nil {
		t.Errorf("no log in status.dir: %v", err)
	}
}

// TestRouteFromHost checks that adding a route the namespace has changes nothing, and that a
// route from the host added while a command runs reaches it too, while the first keeps its host
// port.
func TestRouteFromHost(t *testing.T) {
	c := newCLI(t)
	needs(t, "python3", "curl")

	picked := "from-host --external-ip 127.0.0.1 --internal-port 3000"

	first := inboundPorts(t, c.namespace("web", picked))
	if len(first) != 1 {
		t.Fatalf("route gave inbound routes on %v, want one", first)
	}

	c.start("exec", "web", "--", "python3", "-c", serve, "web")
	waitFor(t, fmt.Sprintf("http://127.0.0.1:%d", first[0]), "web")

	out, _ := c.route("web", picked)
	if got := inboundPorts(t, out); !slices.Equal(got, first) {
		t.Errorf("adding the route again changed the inbound routes from %v to %v", first, got)
	}

	out, _ = c.route("web", "from-host --internal-port 3000")

	both := inboundPorts(t, out)
	if len(both) != 2 || !slices.Contains(both, first[0]) {
		t.Fatalf("after adding a route: %v, want two including %d", both, first[0])
	}

	for _, port := range both {
		waitFor(t, fmt.Sprintf("http://127.0.0.1:%d", port), "web")
	}
}

// TestStuckListenerLeavesTheNamespaceAnswering checks that a command that listens but never accepts
// holds up only the connections to it, not the namespace's other calls: with its accept queue full
// and more connections waiting, get still answers.
func TestStuckListenerLeavesTheNamespaceAnswering(t *testing.T) {
	c := newCLI(t)
	needs(t, "python3")

	port := freePort(t)
	c.namespace("stuck", fromHost(port, 3000))
	c.start("exec", "stuck", "--", "python3", "-c", stuck)

	listening := func() bool {
		out, _ := c.run("get", "stuck")
		return slices.Contains(listeningPorts(t, out), 3000)
	}

	if !eventually(listening, 10*time.Second) {
		t.Fatal("nothing listened on 3000 inside")
	}

	for range 8 {
		conn, err := net.Dial("tcp", fmt.Sprintf("127.0.0.1:%d", port))
		if err != nil {
			t.Fatal(err)
		}

		t.Cleanup(func() { conn.Close() })
	}

	time.Sleep(time.Second)

	start := time.Now()
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)

	defer cancel()

	command := exec.CommandContext(ctx, c.bin, "get", "stuck")
	command.Env = c.env

	if err := command.Run(); err != nil {
		t.Fatalf("get with connections waiting inside: %v after %s", err, time.Since(start))
	}
}

// TestToHost checks that with a route to the host the command reaches the host at the gateway and
// at localhost, where its own listeners come first. Without it, it reaches neither.
func TestToHost(t *testing.T) {
	c := newCLI(t)
	needs(t, "python3")

	tcpPort, shadowed := listenOnHost(t, "tcp"), listenOnHost(t, "host")

	udp, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}

	echoUDP(t, udp)

	udpPort := udp.LocalAddr().(*net.UDPAddr).Port

	tests := []struct {
		name   string
		routes []string
		want   map[string]string
	}{
		{"to-the-host", []string{"to-host"}, map[string]string{
			"gateway-tcp": "tcp",
			"gateway-udp": "udp-ping",
			"localhost":   "tcp",
			"shadowed":    "inside",
		}},
		{"to-the-internet", []string{"to-internet"}, map[string]string{
			"gateway-tcp": "error: ConnectionRefusedError",
			"gateway-udp": "error: TimeoutError",
			"localhost":   "error: ConnectionRefusedError",
			"shadowed":    "inside",
		}},
		{"nowhere", nil, map[string]string{
			"gateway-tcp": "error: ConnectionRefusedError",
			"localhost":   "error: ConnectionRefusedError",
			"shadowed":    "inside",
		}},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			c := c.with(t)
			c.namespace(test.name, test.routes...)

			out, code := c.run("exec", test.name, "--", "python3", "-c", connect, "192.168.127.1",
				strconv.Itoa(tcpPort), strconv.Itoa(udpPort), strconv.Itoa(shadowed))
			if code != 0 {
				t.Fatalf("exec exited %d", code)
			}

			got := results(out)
			for key, value := range test.want {
				if got[key] != value {
					t.Errorf("%s = %q, want %q", key, got[key], value)
				}
			}
		})
	}
}

// TestRouteToHost checks that a route to the host can be added to a running namespace and
// removed, and that a route with a port reaches the host on that port only, mapped to its host
// port.
func TestRouteToHost(t *testing.T) {
	c := newCLI(t)
	needs(t, "python3")

	hostPort := strconv.Itoa(listenOnHost(t, "host"))
	reaches := func(port string) bool {
		_, code := c.run("exec", "web", "--", "python3", "-c", probe, port)
		return code == 0
	}

	c.namespace("web")

	if reaches(hostPort) {
		t.Error("reached the host's localhost without a route to it")
	}

	c.route("web", "to-host")

	if !reaches(hostPort) {
		t.Error("didn't reach the host's localhost with a route to it")
	}

	c.route("web", "to-host --remove")

	if reaches(hostPort) {
		t.Error("reached the host's localhost after its route was removed")
	}

	c.route("web", "to-host --internal-port 5432 --external-port "+hostPort)

	if !reaches("5432") {
		t.Error("localhost:5432 didn't reach the host's port it maps to")
	}

	if reaches(hostPort) {
		t.Error("reached a host port no route names")
	}
}

// TestToHostWithReadOnlySysctls checks that a route to the host reaches the host's localhost
// where /proc/sys is read-only, as it is in a Kubernetes pod.
func TestToHostWithReadOnlySysctls(t *testing.T) {
	c := newCLI(t)
	needs(t, "python3", "unshare")

	hostPort := strconv.Itoa(listenOnHost(t, "host"))

	readOnly := `mount --bind /proc/sys /proc/sys &&
		mount -o remount,bind,ro /proc/sys &&
		exec "$@"`
	create := exec.Command("unshare", "--user", "--map-root-user", "--mount", "--",
		"sh", "-c", readOnly, "sh", c.bin, "create", "pod")
	create.Env = c.env

	if out, err := create.CombinedOutput(); err != nil {
		t.Skipf("can't make /proc/sys read-only here: %v: %s", err, out)
	}

	t.Cleanup(func() { c.run("delete", "pod") })

	if _, code := c.route("pod", "to-host"); code != 0 {
		t.Fatal("couldn't add a route to the host")
	}

	if _, code := c.run("exec", "pod", "--", "python3", "-c", probe, hostPort); code != 0 {
		t.Error("didn't reach the host's localhost with a route to it")
	}
}

// TestExitCodeAndCleanup checks that exec exits with its command's exit code, and processes the
// command left behind end when the namespace is deleted.
func TestExitCodeAndCleanup(t *testing.T) {
	c := newCLI(t)
	c.namespace("exit")

	marker := fmt.Sprintf("%d.%d", 300, time.Now().UnixNano()%1000)

	script := "sleep " + marker + " >/dev/null 2>&1 & exit 7"
	if _, code := c.run("exec", "exit", "--", "sh", "-c", script); code != 7 {
		t.Fatalf("exec exited %d, want 7", code)
	}

	if _, code := c.run("delete", "exit"); code != 0 {
		t.Fatalf("delete exited %d", code)
	}

	time.Sleep(500 * time.Millisecond)

	matches, _ := filepath.Glob("/proc/[0-9]*/cmdline")
	for _, path := range matches {
		cmdline, _ := os.ReadFile(path)
		if strings.Contains(string(cmdline), marker) {
			t.Errorf("%s survived the namespace", strings.ReplaceAll(string(cmdline), "\x00", " "))
		}
	}
}

// TestDeleteEndsEverything checks that nothing started inside outlives the namespace, whether it
// escapes its command's session or keeps forking, and whether the namespace is deleted or its
// daemon is killed.
func TestDeleteEndsEverything(t *testing.T) {
	c := newCLI(t)

	tests := []struct {
		name   string
		script string
		end    func(name string)
	}{
		{
			name:   "double-fork",
			script: "(sleep MARKER >/dev/null 2>&1 &) ; exit 0",
			end:    func(name string) { c.run("delete", name) },
		},
		{
			name:   "setsid",
			script: "setsid sleep MARKER >/dev/null 2>&1 < /dev/null & exit 0",
			end:    func(name string) { c.run("delete", name) },
		},
		{
			name:   "fork-loop",
			script: "while :; do sleep MARKER & done >/dev/null 2>&1",
			end:    func(name string) { c.run("delete", name) },
		},
		{
			name:   "daemon-killed",
			script: "setsid sleep MARKER >/dev/null 2>&1 < /dev/null & exit 0",
			end:    func(name string) { killDaemon(t, c, name) },
		},
	}

	for i, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			c.namespace(test.name)

			marker := fmt.Sprintf("%d.%d", 400+i, time.Now().UnixNano()%1000)
			script := strings.ReplaceAll(test.script, "MARKER", marker)

			c.start("exec", test.name, "--", "sh", "-c", script)

			if !eventually(func() bool { return len(running(marker)) > 0 }, 5*time.Second) {
				t.Fatal("the command didn't start")
			}

			test.end(test.name)

			if !eventually(func() bool { return len(running(marker)) == 0 }, 5*time.Second) {
				t.Errorf("survived the namespace: %q", running(marker))
			}
		})
	}
}

// killDaemon kills the daemon of the namespace `name` with SIGKILL: the parent of its helper.
func killDaemon(t *testing.T, c cli, name string) {
	t.Helper()

	var namespace api.Namespace
	if out, _ := c.run("get", name); json.Unmarshal([]byte(out), &namespace) != nil {
		t.Fatalf("get %s: %q", name, out)
	}

	stat, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", namespace.Status.PID))
	if err != nil {
		t.Fatal(err)
	}

	fields := strings.Fields(string(stat[strings.LastIndexByte(string(stat), ')')+1:]))

	var daemon int
	if _, err := fmt.Sscan(fields[1], &daemon); err != nil {
		t.Fatal(err)
	}

	if err := syscall.Kill(daemon, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
}

// running lists the command lines of the processes whose command line contains `marker`.
func running(marker string) []string {
	var found []string

	matches, _ := filepath.Glob("/proc/[0-9]*/cmdline")
	for _, path := range matches {
		cmdline, _ := os.ReadFile(path)
		if strings.Contains(string(cmdline), marker) {
			found = append(found, strings.ReplaceAll(string(cmdline), "\x00", " "))
		}
	}

	return found
}

// TestExecSignal checks that interrupting one exec ends its command with exit status 130, and
// leaves the namespace and its other commands running.
func TestExecSignal(t *testing.T) {
	c := newCLI(t)
	c.namespace("signal")

	interrupted := c.start("exec", "signal", "--", "sleep", "60")

	other := c.command("exec", "signal", "--", "sh", "-c", "sleep 2; echo done")

	var out strings.Builder

	other.Stdout = &out

	if err := other.Start(); err != nil {
		t.Fatal(err)
	}

	time.Sleep(500 * time.Millisecond)

	_ = interrupted.Process.Signal(os.Interrupt)
	_ = interrupted.Wait()

	if code := interrupted.ProcessState.ExitCode(); code != 130 {
		t.Errorf("interrupted exec exited %d, want 130", code)
	}

	if err := other.Wait(); err != nil || out.String() != "done\n" {
		t.Errorf("the other command: %v, %q; want it to finish", err, out.String())
	}
}

// TestExecTimeoutEndsAStoppedCommand checks that timeout(1) ends a command exec runs that has
// stopped, as timeout sends SIGCONT after SIGTERM, and exec passes both on.
func TestExecTimeoutEndsAStoppedCommand(t *testing.T) {
	needs(t, "timeout")

	c := newCLI(t)
	c.namespace("stopped")

	command := exec.Command("timeout", "1", c.bin, "exec", "stopped", "sh", "-c", "kill -STOP $$")
	command.Env = c.env

	if err := command.Start(); err != nil {
		t.Fatal(err)
	}

	done := make(chan struct{})

	go func() {
		_ = command.Wait()

		close(done)
	}()

	select {
	case <-done:
	case <-time.After(10 * time.Second):
		_ = command.Process.Kill()

		t.Fatal("timeout 1 exec of a stopped command ran over 10s")
	}

	if code := command.ProcessState.ExitCode(); code != 124 {
		t.Errorf("timeout exited %d, want 124", code)
	}
}

// TestExecDoesNotInheritTheHelperSocket checks that commands inside don't inherit the socket the
// daemon talks to the helper over.
func TestExecDoesNotInheritTheHelperSocket(t *testing.T) {
	c := newCLI(t)
	c.namespace("fds")

	out, code := c.run("exec", "fds", "--", "sh", "-c", "readlink /proc/$$/fd/3 || true")
	if code != 0 || strings.Contains(out, "socket:") {
		t.Errorf("exec: %d, %q; want fd 3 not to be a socket", code, out)
	}
}

// TestOwnProc checks that /proc inside shows the namespace's own pids, so that a command's pid is
// its pid in /proc, and that a command inside can create a namespace of its own.
func TestOwnProc(t *testing.T) {
	c := newCLI(t)
	c.namespace("proc")

	script := `echo $$; exec cut -d" " -f1 /proc/self/stat`

	out, code := c.run("exec", "proc", "--", "sh", "-c", script)
	if lines := strings.Fields(out); code != 0 || len(lines) != 2 || lines[0] != lines[1] {
		t.Errorf("exec: %d, %q; want the shell's pid twice", code, out)
	}

	out, code = c.run("exec", "proc", "--", c.bin, "create", "nested")
	if code != 0 {
		t.Errorf("create inside: %d, %q; want 0", code, out)
	}

	_ = c.command("delete", "nested").Run()
}

// TestOwnProcWhereProcIsCovered checks that commands see their own pids in /proc where the host
// covers part of it, as Kubernetes does, which leaves a namespace unable to mount a /proc of its
// own.
func TestOwnProcWhereProcIsCovered(t *testing.T) {
	c := newCLI(t)
	needs(t, "unshare")

	cover := `mount --bind /dev/null /proc/uptime && exec "$@"`
	create := exec.Command("unshare", "--user", "--map-root-user", "--mount", "--",
		"sh", "-c", cover, "sh", c.bin, "create", "covered")
	create.Env = c.env

	if out, err := create.CombinedOutput(); err != nil {
		t.Skipf("can't cover /proc/uptime here: %v: %s", err, out)
	}

	t.Cleanup(func() { c.run("delete", "covered") })

	script := `echo $$; exec cut -d" " -f1 /proc/self/stat`

	out, code := c.run("exec", "covered", "--", "sh", "-c", script)
	if lines := strings.Fields(out); code != 0 || len(lines) != 2 || lines[0] != lines[1] {
		t.Errorf("exec: %d, %q; want the shell's pid twice", code, out)
	}
}

// TestExecHasNoCapabilities checks that commands inside have no capabilities, nor any they could
// gain from a file's inheritable capabilities.
func TestExecHasNoCapabilities(t *testing.T) {
	c := newCLI(t)
	c.namespace("caps")

	out, code := c.run("exec", "caps", "--", "grep", "^Cap[IPEA]", "/proc/self/status")
	if code != 0 || strings.Count(out, "0000000000000000") != 4 {
		t.Errorf("exec: %d, %q; want no capabilities", code, out)
	}
}

// TestListAndDelete checks that list shows a running namespace, and delete ends the commands in it
// and the namespace.
func TestListAndDelete(t *testing.T) {
	c := newCLI(t)
	c.namespace("web")

	command := c.start("exec", "web", "--", "sleep", "60")

	exited := make(chan struct{})

	go func() {
		_ = command.Wait()

		close(exited)
	}()

	var listed []api.Namespace
	if out, _ := c.run("list"); json.Unmarshal([]byte(out), &listed) != nil ||
		len(listed) != 1 || listed[0].Name != "web" || listed[0].Status == nil {
		t.Errorf("list = %q, want web with its status", out)
	}

	if _, code := c.run("delete", "web"); code != 0 {
		t.Fatalf("delete exited %d", code)
	}

	select {
	case <-exited:
	case <-time.After(5 * time.Second):
		t.Error("the command exec started outlived delete")
	}

	if _, code := c.run("get", "web"); code == 0 {
		t.Error("get found web after delete")
	}
}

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

// TestExecStartFailure checks that exec exits 127 for a command it can't find and 126 for one it
// can't run, and says why. It takes a command without --.
func TestExecStartFailure(t *testing.T) {
	c := newCLI(t)
	c.namespace("fail")

	file := filepath.Join(t.TempDir(), "not-executable")
	if err := os.WriteFile(file, []byte("echo hi\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name    string
		command []string
		code    int
		stderr  string
	}{
		{"not on PATH", []string{"no-such-command"}, 127, "no-such-command: not found on PATH"},
		{"no such file", []string{"/no/such/command"}, 127, "no such file or directory"},
		{"not executable", []string{file}, 126, "permission denied"},
		{"a directory", []string{t.TempDir()}, 126, "permission denied"},
		{"exits 3", []string{"sh", "-c", "exit 3"}, 3, ""},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			args := append([]string{"exec", "fail"}, test.command...)
			if _, stderr, code := c.with(t).runWithStderr(args...); code != test.code ||
				!strings.Contains(stderr, test.stderr) {
				t.Errorf("exec exited %d: %q; want %d: %q", code, stderr, test.code, test.stderr)
			}
		})
	}

	out, _ := c.run("exec", "fail", "ls", "-d", "/")
	if out != "/\n" {
		t.Errorf("exec fail ls -d / = %q", out)
	}

	onPath := c
	onPath.env = append(slices.Clone(c.env), "PATH="+filepath.Dir(file)+":"+os.Getenv("PATH"))

	_, stderr, code := onPath.runWithStderr("exec", "fail", "not-executable")
	if code != 126 || !strings.Contains(stderr, "not executable") {
		t.Errorf("exec of a file on PATH that isn't executable exited %d: %q", code, stderr)
	}
}

// TestLargeSpec checks that a spec too big for a command line still creates a namespace.
func TestLargeSpec(t *testing.T) {
	c := newCLI(t)

	var routes []string
	for port := 1; port <= 4000; port++ {
		routes = append(routes, fmt.Sprintf(`{"to_host": {"internal_port": %d}}`, port))
	}

	file := filepath.Join(t.TempDir(), "large.json")

	spec := `{"routes": [` + strings.Join(routes, ",") + `]}`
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
		{"an unknown field", "PUT", "/v1/namespace", `{"routes": [], "bogus": 1}`, 400},
		{"null", "PUT", "/v1/namespace", `null`, 400},
		{"two objects", "PUT", "/v1/namespace", `{"routes": []} {}`, 400},
		{"nothing", "PUT", "/v1/namespace", ``, 400},
		{"an empty route", "PUT", "/v1/namespace", `{"routes": [{}]}`, 422},
		{
			"over the size limit", "PUT", "/v1/namespace",
			`{"routes": []}` + strings.Repeat(" ", 17<<20), 413,
		},
		{"the wrong method", "POST", "/v1/namespace", ``, 405},
		{"an unknown path in the namespace", "PUT", "/v1/namespace/spec", `{"routes": []}`, 404},
		{"a removal of no kind", "DELETE", "/v1/namespace/routes", `{}`, 422},
		{
			"a removal that matches nothing",
			"DELETE",
			"/v1/namespace/routes",
			`{"to_host": {}}`,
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

// TestListBrokenNamespace checks that list shows a namespace that doesn't answer with an error,
// says why on stderr, and lists the others.
func TestListBrokenNamespace(t *testing.T) {
	c := newCLI(t)
	c.namespace("fine")

	if err := os.MkdirAll(paths.NamespaceDir(c.dir(), "broken"), 0o700); err != nil {
		t.Fatal(err)
	}

	l, err := unixsocket.Listen("unix", paths.APISocket(c.dir(), "broken"))
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()

	go func() {
		for {
			conn, err := l.Accept()
			if err != nil {
				return
			}

			_, _ = io.Copy(io.Discard, io.LimitReader(conn, 1))
			conn.Close()
		}
	}()

	var listed []struct {
		Name  string `json:"name"`
		Error string `json:"error"`
	}

	out, stderr, code := c.runWithStderr("list")
	if code != 0 || json.Unmarshal([]byte(out), &listed) != nil || len(listed) != 2 ||
		listed[0].Name != "broken" || listed[0].Error == "" ||
		listed[1].Name != "fine" || listed[1].Error != "" ||
		!strings.Contains(stderr, "broken:") {
		t.Errorf("list exited %d: %q, %q; want broken with an error, then fine", code, out, stderr)
	}
}

// TestListNothingRunning checks that list prints [] when no namespace is running.
func TestListNothingRunning(t *testing.T) {
	c := newCLI(t)

	if out, code := c.run("list"); code != 0 || out != "[]\n" {
		t.Errorf("list with nothing running exited %d: %q, want []", code, out)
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

// TestRouteFileChecksRangesFirst checks that a subnet or mtu no namespace can have is refused as
// such, rather than as a change to a running namespace.
func TestRouteFileChecksRangesFirst(t *testing.T) {
	c := newCLI(t)
	c.namespace("web")

	tests := []struct {
		name  string
		stdin string
		want  string
	}{
		{"an mtu", `{"mtu": 99999}`, "isn't from 68 to 65520"},
		{"a subnet", `{"subnet": "8.8.8.0/24"}`, "isn't a private IPv4 subnet"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			command := c.command("route", "web", "-f", "-")
			command.Stdin = strings.NewReader(test.stdin)

			if out, _ := command.CombinedOutput(); !strings.Contains(string(out), test.want) {
				t.Errorf("%q, want %q", out, test.want)
			}
		})
	}
}

// TestDeleteRemovesFolder checks that delete removes the namespace's folder, with its log, so a
// namespace created again under the name starts a log of its own.
func TestDeleteRemovesFolder(t *testing.T) {
	c := newCLI(t)

	c.namespace("logged")
	c.run("delete", "logged")

	if _, err := os.Stat(paths.NamespaceDir(c.dir(), "logged")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the folder after delete: %v, want it gone", err)
	}

	c.namespace("logged")

	log, err := os.ReadFile(paths.LogFile(c.dir(), "logged"))
	if err != nil {
		t.Fatal(err)
	}

	if n := strings.Count(string(log), ": starting logged ---"); n != 1 {
		t.Errorf("the log has %d starts, want 1: %s", n, log)
	}
}

// TestLoopbackResolver checks that names resolve inside with a route to the internet when the
// host's resolver is on a loopback address, as systemd-resolved's is, though inside that address is
// the namespace's own.
func TestLoopbackResolver(t *testing.T) {
	c := newCLI(t)
	needs(t, "python3")

	udp, err := net.ListenPacket("udp", "127.0.0.153:53")
	if err != nil {
		t.Skipf("can't serve DNS on the host's loopback: %v", err)
	}

	echoUDP(t, udp)

	tcp, err := net.Listen("tcp", "127.0.0.153:53")
	if err != nil {
		t.Skipf("can't serve DNS on the host's loopback: %v", err)
	}

	echoTCP(t, tcp)

	resolvConf := filepath.Join(t.TempDir(), "resolv.conf")
	if err := os.WriteFile(resolvConf, []byte("nameserver 127.0.0.153\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	c.env = append(c.env, "NETWORK_NAMESPACE_RESOLV_CONF="+resolvConf)
	answered := map[string]string{"udp": "udp-query", "tcp": "tcp-query"}
	refused := map[string]string{
		"udp": "error: TimeoutError",
		"tcp": "error: ConnectionRefusedError",
	}

	tests := []struct {
		name   string
		routes []string
		want   map[string]string
	}{
		{"to-the-internet", []string{"to-internet"}, answered},
		{
			"to-the-internet-on-443-only",
			[]string{"to-internet --external-port 443", "to-host"},
			answered,
		},
		{"to-the-host-only", []string{"to-host"}, refused},
		{"nowhere", nil, refused},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			c := c.with(t)
			c.namespace(test.name, test.routes...)

			out, code := c.run("exec", test.name, "--", "python3", "-c", query)
			if code != 0 {
				t.Fatalf("exec exited %d", code)
			}

			got := results(out)
			for key, value := range test.want {
				if got[key] != value {
					t.Errorf("%s = %q, want %q", key, got[key], value)
				}
			}
		})
	}
}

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
			`{"routes":[{"from_host":{"internal_port":%[1]d,"external_port":%[1]d}},`+
				`{"to_host":{"internal_port":%[2]s}}]}`,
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
	needs(t, "docker", "python3")

	if out, err := exec.Command("docker", "compose", "version").CombinedOutput(); err != nil {
		t.Skipf("needs Docker Compose: %v: %s", err, out)
	}

	names := []string{"compose-1", "compose-2"}

	for _, name := range names {
		dir := composeApp(t, name)

		createFrom(t, c, name, `{"routes":[{"to_docker":{}}]}`)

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

// TestManyBootsInOneSandbox runs the sequence for several stacks in one sandbox, one per phone:
// boot each on the same ports, find the ports it opened, one of them late, and expose each stack
// on a loopback address of its own at the same port numbers, where a device host's forward reaches
// it.
func TestManyBootsInOneSandbox(t *testing.T) {
	c := newCLI(t)
	needs(t, "python3")

	stackPorts := []int{3000, 8081, 9999}

	for i, name := range []string{"phone-1", "phone-2", "phone-3"} {
		c.namespace(name)
		c.start("exec", name, "--", "python3", "-c", boot, name, "3000", "8081", "9999@1")

		waitListening(t, c, name, stackPorts...)

		ip := fmt.Sprintf("127.0.0.%d", 11+i)
		for _, port := range stackPorts {
			route := fmt.Sprintf("from-host --internal-port %d --external-port %d --external-ip %s",
				port, port, ip)
			if _, code := c.route(name, route); code != 0 {
				t.Fatalf("%s: route %s failed", name, route)
			}
		}

		for _, port := range stackPorts {
			waitFor(t, fmt.Sprintf("http://%s:%d", ip, port), name)
		}
	}
}

// createFrom creates the namespace `name` from `spec`, the namespace as JSON, and deletes it when
// the test ends.
func createFrom(t *testing.T, c cli, name, spec string) {
	t.Helper()

	create := c.command("create", name, "-f", "-")
	create.Stdin = strings.NewReader(spec)

	if out, err := create.CombinedOutput(); err != nil {
		t.Fatalf("create %s: %v: %s", name, err, out)
	}

	t.Cleanup(func() { _ = c.command("delete", name).Run() })
}

// waitListening waits until the namespace `name` shows each of `ports` in listening_ports.
func waitListening(t *testing.T, c cli, name string, ports ...int) {
	t.Helper()

	listening := func() bool {
		out, _ := c.run("get", name)
		got := listeningPorts(t, out)

		return !slices.ContainsFunc(ports, func(p int) bool { return !slices.Contains(got, p) })
	}

	if !eventually(listening, 10*time.Second) {
		out, _ := c.run("get", name)
		t.Fatalf("%s listens on %v, want %v", name, listeningPorts(t, out), ports)
	}
}

// TestBlockedDomains checks that DNS queries for a blocked name, or a name under it, get NXDOMAIN
// from the namespace, while other names, a lookalike among them, go on to the resolver.
func TestBlockedDomains(t *testing.T) {
	c := newCLI(t)
	needs(t, "python3")

	udp, err := net.ListenPacket("udp", "127.0.0.154:53")
	if err != nil {
		t.Skipf("can't serve DNS on the host's loopback: %v", err)
	}

	echoUDP(t, udp)

	resolvConf := filepath.Join(t.TempDir(), "resolv.conf")
	if err := os.WriteFile(resolvConf, []byte("nameserver 127.0.0.154\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	c.env = append(c.env, "NETWORK_NAMESPACE_RESOLV_CONF="+resolvConf)
	c.namespace("dns", "to-internet --blocked-domain blocked.test")

	out, code := c.run("exec", "dns", "--", "python3", "-c", lookup,
		"blocked.test", "API.Blocked.Test", "allowed.test", "notblocked.test")
	if code != 0 {
		t.Fatalf("exec exited %d", code)
	}

	want := map[string]string{
		"blocked.test":     "rcode-3",
		"API.Blocked.Test": "rcode-3",
		"allowed.test":     "forwarded",
		"notblocked.test":  "forwarded",
	}

	got := results(out)
	for name, result := range want {
		if got[name] != result {
			t.Errorf("%s: %q, want %q", name, got[name], result)
		}
	}
}

// TestExecNotRunning checks that exec exits 125 when it fails itself, as when the namespace isn't
// running.
func TestExecNotRunning(t *testing.T) {
	c := newCLI(t)

	_, stderr, code := c.runWithStderr("exec", "missing", "true")
	if code != 125 || !strings.Contains(stderr, "no namespace of that name is running") {
		t.Errorf("exec in a namespace that isn't running exited %d: %q", code, stderr)
	}
}

// TestRouteRemove checks that --remove removes the routes that have every field given, matching a
// route from the host by the port it picked, and that it's an error when none does.
func TestRouteRemove(t *testing.T) {
	c := newCLI(t)

	out := c.namespace(
		"web",
		"from-host --internal-port 3000",
		"to-internet",
		"to-host --internal-port 5432",
	)

	picked := inboundPorts(t, out)
	if len(picked) != 1 {
		t.Fatalf("route gave inbound routes on %v, want one", picked)
	}

	for _, route := range []string{
		fmt.Sprintf("from-host --external-port %d --remove", picked[0]),
		"to-internet --remove",
	} {
		if _, code := c.route("web", route); code != 0 {
			t.Errorf("route web %s exited %d", route, code)
		}
	}

	_, stderr, code := c.runWithStderr("route", "web", "to-internet", "--remove")
	if code != 125 || !strings.Contains(stderr, "no route matches to-internet") {
		t.Errorf("removing a route the namespace hasn't exited %d: %q", code, stderr)
	}

	out, _ = c.run("get", "web")
	if strings.Contains(out, "from_host") || strings.Contains(out, "to_internet") ||
		!strings.Contains(out, "to_host") {
		t.Errorf("get web = %s, want only the route to the host", out)
	}
}

// TestRouteFile checks that route -f adds a file's routes, and that -f doesn't go with a KIND or
// --remove.
func TestRouteFile(t *testing.T) {
	c := newCLI(t)
	c.namespace("web", "to-host --internal-port 5432")

	tests := []struct {
		name  string
		args  []string
		stdin string
		code  int
		want  []string
	}{
		{
			"adding", []string{"-f", "-"}, `{"routes": [{"to_internet": {}}]}`, 0,
			[]string{"to_host", "to_internet"},
		},
		{"another name", []string{"-f", "-"}, `{"name": "api", "routes": []}`, 125, nil},
		{"with a kind", []string{"to-internet", "-f", "-"}, `{"routes": []}`, 125, nil},
		{"with --remove", []string{"-f", "-", "--remove"}, `{"routes": []}`, 125, nil},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			command := c.command(append([]string{"route", "web"}, test.args...)...)
			command.Stdin = strings.NewReader(test.stdin)

			out, _ := command.Output()
			if code := command.ProcessState.ExitCode(); code != test.code {
				t.Errorf("exited %d, want %d", code, test.code)
				return
			}

			if test.code != 0 {
				return
			}

			for _, kind := range []string{"to_host", "to_internet"} {
				got, want := strings.Contains(string(out), kind), slices.Contains(test.want, kind)
				if got != want {
					t.Errorf("%s in %s is %v, want %v", kind, out, got, want)
				}
			}
		})
	}
}

// TestRouteNotRunning checks that route doesn't create a namespace, and says it isn't running.
func TestRouteNotRunning(t *testing.T) {
	c := newCLI(t)

	_, stderr, code := c.runWithStderr("route", "missing", "to-internet")
	if code != 125 || !strings.Contains(stderr, "no namespace of that name is running") {
		t.Errorf("route on a namespace that isn't running exited %d: %q", code, stderr)
	}
}

// TestRouteReplacesPickedPort checks that a route from the host on the host port a picked port
// listens on replaces that route.
func TestRouteReplacesPickedPort(t *testing.T) {
	c := newCLI(t)
	needs(t, "python3", "curl")

	ports := inboundPorts(
		t,
		c.namespace("picked", "from-host --external-ip 127.0.0.1 --internal-port 3000"),
	)
	if len(ports) != 1 {
		t.Fatalf("route gave inbound routes on %v, want one", ports)
	}

	c.start("exec", "picked", "--", "python3", "-c",
		strings.Replace(serve, "3000", "4000", 1), "four")

	out, code := c.route("picked", fromHost(ports[0], 4000))
	if code != 0 {
		t.Fatalf("route on the picked port exited %d", code)
	}

	if got := inboundPorts(t, out); !slices.Equal(got, ports) {
		t.Errorf("inbound routes on %v, want only %v", got, ports)
	}

	waitFor(t, fmt.Sprintf("http://127.0.0.1:%d", ports[0]), "four")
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
		`{"routes": [{"from_host": {"external_ip": "127.0.0.1", "external_port": %d, `+
			`"internal_port": 3000}}]}`,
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
		command := exec.Command("go", "build", "-o", binary, ".")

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

// dir is where the binary keeps namespaces.
func (c cli) dir() string {
	return filepath.Join(c.home, ".network-namespace")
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

// start starts the binary in the background, and kills it when the test ends.
func (c cli) start(args ...string) *exec.Cmd {
	c.t.Helper()

	command := c.command(args...)
	if err := command.Start(); err != nil {
		c.t.Fatal(err)
	}

	c.t.Cleanup(func() {
		_ = command.Process.Kill()
		_ = command.Wait()
	})

	return command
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

// serve is a Python HTTP server on 127.0.0.1:3000 that answers every GET with its first argument.
const serve = `
import http.server, socketserver, sys
class H(http.server.BaseHTTPRequestHandler):
    def do_GET(self):
        self.send_response(200); self.end_headers(); self.wfile.write(sys.argv[1].encode())
    def log_message(self, *args): pass
socketserver.TCPServer(("127.0.0.1", 3000), H).serve_forever()
`

// boot is a Python program that stands in for a boot: it answers every GET with its first argument
// on each port it's given after that, on every address, a port given as PORT@SECONDS only after
// that long.
const boot = `
import http.server, socketserver, sys, threading, time
reply = sys.argv[1].encode()
class H(http.server.BaseHTTPRequestHandler):
    def do_GET(self):
        self.send_response(200); self.end_headers(); self.wfile.write(reply)
    def log_message(self, *args): pass
def serve(port, delay):
    time.sleep(delay)
    socketserver.TCPServer(("0.0.0.0", port), H).serve_forever()
for spec in sys.argv[2:]:
    port, _, delay = spec.partition("@")
    threading.Thread(target=serve, args=(int(port), float(delay or 0)), daemon=True).start()
threading.Event().wait()
`

// fetch is a Python program that prints what GET on the URL in its first argument answers.
const fetch = `
import sys, urllib.request
print(urllib.request.urlopen(sys.argv[1], timeout=5).read().decode())
`

// lookup is a Python program that sends a DNS query for each name it's given to 127.0.0.154:53,
// and prints the name with "forwarded" if the resolver echoed it, or the answer's rcode.
const lookup = `
import socket, struct, sys
def query(name):
    labels = b"".join(bytes([len(l)]) + l.encode() for l in name.split("."))
    header = struct.pack(">HHHHHH", 7, 0x0100, 1, 0, 0, 0)
    message = header + labels + b"\x00" + struct.pack(">HH", 1, 1)
    s = socket.socket(socket.AF_INET, socket.SOCK_DGRAM)
    s.settimeout(2)
    s.sendto(message, ("127.0.0.154", 53))
    reply = s.recvfrom(512)[0]
    return "forwarded" if reply.startswith(b"udp-") else "rcode-%d" % (reply[3] & 15)
for name in sys.argv[1:]:
    print(name, query(name))
`

// stuck is a Python program that listens on 127.0.0.1:3000 and never accepts.
const stuck = `
import socket, time
server = socket.socket()
server.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
server.bind(("127.0.0.1", 3000))
server.listen(0)
time.sleep(60)
`

// connect is a Python program that tries the host over TCP and UDP at the gateway and at
// localhost, while it listens on the port it calls shadowed itself, and prints each result on a
// line of its own.
const connect = `
import socket, sys, threading, time
def tcp(host, port):
    try:
        s = socket.create_connection((host, int(port)), timeout=3)
        data = s.recv(100).decode()
        s.close()
        return data
    except Exception as e:
        return "error: %s" % type(e).__name__
def udp(host, port):
    s = socket.socket(socket.AF_INET, socket.SOCK_DGRAM)
    s.settimeout(1)
    s.sendto(b"ping", (host, int(port)))
    try:
        return s.recvfrom(100)[0].decode()
    except Exception as e:
        return "error: %s" % type(e).__name__
gateway, tcp_port, udp_port, shadowed = sys.argv[1:]
server = socket.socket()
server.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
server.bind(("127.0.0.1", int(shadowed)))
server.listen()
def serve():
    while True:
        c, _ = server.accept()
        c.sendall(b"inside")
        c.close()
threading.Thread(target=serve, daemon=True).start()
time.sleep(0.5)
print("gateway-tcp", tcp(gateway, tcp_port))
print("gateway-udp", udp(gateway, udp_port))
print("localhost", tcp("127.0.0.1", tcp_port))
print("shadowed", tcp("127.0.0.1", shadowed))
`

// probe is a Python program that exits 0 if 127.0.0.1 on the port in its first argument answers
// "host".
const probe = `
import socket, sys
try:
    s = socket.create_connection(("127.0.0.1", int(sys.argv[1])), timeout=3)
    sys.exit(0 if s.recv(100) == b"host" else 1)
except OSError:
    sys.exit(1)
`

// query is a Python program that sends a query to 127.0.0.153:53 over UDP and TCP and prints each
// answer on a line of its own.
const query = `
import socket, sys
def udp():
    s = socket.socket(socket.AF_INET, socket.SOCK_DGRAM)
    s.settimeout(2)
    s.sendto(b"query", ("127.0.0.153", 53))
    try:
        return s.recvfrom(100)[0].decode()
    except Exception as e:
        return "error: %s" % type(e).__name__
def tcp():
    try:
        s = socket.create_connection(("127.0.0.153", 53), timeout=3)
        s.sendall(b"query")
        return s.recv(100).decode()
    except Exception as e:
        return "error: %s" % type(e).__name__
print("udp", udp())
print("tcp", tcp())
`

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

// echoUDP answers every datagram on `conn` with "udp-" and the datagram, until the test ends.
func echoUDP(t *testing.T, conn net.PacketConn) {
	t.Helper()

	t.Cleanup(func() { conn.Close() })

	go func() {
		buffer := make([]byte, 100)

		for {
			n, from, err := conn.ReadFrom(buffer)
			if err != nil {
				return
			}

			_, _ = conn.WriteTo(append([]byte("udp-"), buffer[:n]...), from)
		}
	}()
}

// echoTCP answers the first read of every connection to `l` with "tcp-" and what it read, until
// the test ends.
func echoTCP(t *testing.T, l net.Listener) {
	t.Helper()

	t.Cleanup(func() { l.Close() })

	go func() {
		for {
			conn, err := l.Accept()
			if err != nil {
				return
			}

			buffer := make([]byte, 100)
			n, _ := conn.Read(buffer)
			_, _ = conn.Write(append([]byte("tcp-"), buffer[:n]...))
			conn.Close()
		}
	}()
}

// fromHost is a route from the host's 127.0.0.1:`externalPort` to `internalPort` inside.
func fromHost(externalPort, internalPort int) string {
	return fmt.Sprintf(
		"from-host --external-ip 127.0.0.1 --external-port %d --internal-port %d",
		externalPort,
		internalPort,
	)
}

// results reads the "key value" lines a Python program printed.
func results(out string) map[string]string {
	got := map[string]string{}

	for line := range strings.Lines(out) {
		if key, value, ok := strings.Cut(strings.TrimSuffix(line, "\n"), " "); ok {
			got[key] = value
		}
	}

	return got
}

// inboundPorts returns the host ports of the inbound routes in a namespace as get prints it.
func inboundPorts(t *testing.T, out string) []int {
	t.Helper()

	var namespace struct {
		Routes []struct {
			FromHost *struct {
				ExternalPort int `json:"external_port"`
			} `json:"from_host"`
		} `json:"routes"`
	}

	if err := json.Unmarshal([]byte(out), &namespace); err != nil {
		t.Fatalf("%v: %s", err, out)
	}

	var ports []int

	for _, route := range namespace.Routes {
		if route.FromHost != nil {
			ports = append(ports, route.FromHost.ExternalPort)
		}
	}

	return ports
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

// TestRouteFileTakesGetBack checks that get's output, routes with their picked values filled in,
// can go back to route -f and replace -f without opening a second host port.
func TestRouteFileTakesGetBack(t *testing.T) {
	c := newCLI(t)
	c.namespace("back")

	c.run("route", "back", "from-host", "--internal-port", "3000")

	out, _ := c.run("get", "back")
	before := inboundPorts(t, out)

	tests := []struct {
		name string
		args []string
	}{
		{"added", []string{"route", "back", "-f", "-"}},
		{"replaced", []string{"replace", "back", "-f", "-"}},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			command := c.with(t).command(test.args...)
			command.Stdin = strings.NewReader(out)

			if result, err := command.CombinedOutput(); err != nil {
				t.Fatalf("%v: %s", err, result)
			}

			after, _ := c.with(t).run("get", "back")
			if got := inboundPorts(t, after); !slices.Equal(got, before) {
				t.Errorf("host ports %v, want %v", got, before)
			}
		})
	}
}

// TestReplace checks that replace creates a namespace that isn't running, makes a running one
// exactly what the file says, and refuses a change to its subnet or another namespace's file.
func TestReplace(t *testing.T) {
	c := newCLI(t)

	t.Cleanup(func() { _ = c.command("delete", "replaced").Run() })

	tests := []struct {
		name  string
		stdin string
		code  int
		want  []string
	}{
		{"creating", `{"routes": [{"to_host": {"internal_port": 5432}}]}`, 0, []string{"to_host"}},
		{
			"replacing",
			`{"name": "replaced", "routes": [{"to_internet": {}}]}`,
			0,
			[]string{"to_internet"},
		},
		{"another subnet", `{"routes": [], "subnet": "10.8.0.0/24"}`, 125, nil},
		{"another name", `{"name": "other", "routes": []}`, 125, nil},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			command := c.with(t).command("replace", "replaced", "-f", "-")
			command.Stdin = strings.NewReader(test.stdin)

			out, _ := command.Output()
			if code := command.ProcessState.ExitCode(); code != test.code {
				t.Fatalf("exited %d, want %d: %s", code, test.code, out)
			}

			if test.code != 0 {
				return
			}

			for _, kind := range []string{"to_host", "to_internet"} {
				got, want := strings.Contains(string(out), kind), slices.Contains(test.want, kind)
				if got != want {
					t.Errorf("%s in %s is %v, want %v", kind, out, got, want)
				}
			}
		})
	}
}
