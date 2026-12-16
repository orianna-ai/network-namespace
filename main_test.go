package main

import (
	"bufio"
	"context"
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

// These tests run the real binary, so they need what it needs from the kernel: unprivileged user
// and network namespaces and an openable /dev/net/tun. They skip where those aren't available.

var (
	buildOnce sync.Once
	binary    string
	buildErr  error
)

func build(t *testing.T) string {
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
			buildErr = fmt.Errorf("%v: %s", err, out)
		}
	})
	if buildErr != nil {
		t.Fatal(buildErr)
	}

	env := testEnv(t)
	probe := exec.Command(binary, "configure", "probe")
	probe.Env = env
	if out, err := probe.CombinedOutput(); err != nil {
		t.Skipf("can't create namespaces here: %v: %s", err, out)
	}
	remove := exec.Command(binary, "delete", "probe")
	remove.Env = env
	_ = remove.Run()
	return binary
}

// namespace configures the namespace `name` with `args`, and deletes it when the test ends.
func namespace(t *testing.T, bin string, env []string, name string, args ...string) {
	t.Helper()
	configure := exec.Command(bin, append([]string{"configure", name}, args...)...)
	configure.Env = env
	if out, err := configure.CombinedOutput(); err != nil {
		t.Fatalf("configure %s: %v: %s", name, err, out)
	}
	t.Cleanup(func() {
		remove := exec.Command(bin, "delete", name)
		remove.Env = env
		_ = remove.Run()
	})
}

func testEnv(t *testing.T) []string {
	return append(os.Environ(), "HOME="+t.TempDir())
}

func python(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("needs python3")
	}
}

func freePort(t *testing.T) int {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port
}

const serve = `
import http.server, socketserver, sys
class H(http.server.BaseHTTPRequestHandler):
    def do_GET(self):
        self.send_response(200); self.end_headers(); self.wfile.write(sys.argv[1].encode())
    def log_message(self, *args): pass
socketserver.TCPServer(("127.0.0.1", 3000), H).serve_forever()
`

func get(url string) (string, error) {
	command := exec.Command("curl", "-s", "-m", "2", url)
	out, err := command.Output()
	return string(out), err
}

func waitFor(t *testing.T, url, want string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		got, _ := get(url)
		if got == want {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("GET %s = %q, want %q", url, got, want)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// Two commands listen on the same port, each in its own namespace, reached through different host
// ports.
func TestSamePortInTwoNamespaces(t *testing.T) {
	bin := build(t)
	python(t)
	if _, err := exec.LookPath("curl"); err != nil {
		t.Skip("needs curl")
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	env := testEnv(t)
	for _, name := range []string{"a", "b"} {
		port := freePort(t)
		namespace(t, bin, env, name, "--inbound", fmt.Sprintf("127.0.0.1:%d:3000", port))
		command := exec.CommandContext(ctx, bin, "exec", name, "--", "python3", "-c", serve, name)
		command.Env = env
		if err := command.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = command.Process.Kill(); _ = command.Wait() })
		waitFor(t, fmt.Sprintf("http://127.0.0.1:%d", port), name)
	}

	if got, _ := get("http://127.0.0.1:3000"); got != "" {
		t.Errorf("port 3000 on the host answered %q: a namespace's port leaked", got)
	}

	get := exec.Command(bin, "get", "a")
	get.Env = env
	out, err := get.Output()
	if err != nil || !strings.Contains(strings.Join(strings.Fields(string(out)), ""), `"listening_ports":[3000]`) {
		t.Errorf("get a = %s, %v; want listening on 3000", out, err)
	}
}

// A command listening only on ::1, as a dev server bound to "localhost" can, is reached too.
func TestInboundIPv6(t *testing.T) {
	bin := build(t)
	python(t)
	if _, err := exec.LookPath("curl"); err != nil {
		t.Skip("needs curl")
	}

	if l, err := net.Listen("tcp6", "[::1]:0"); err != nil {
		t.Skipf("no IPv6 here: %v", err)
	} else {
		l.Close()
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	port := freePort(t)
	serveIPv6 := strings.Replace(serve, `socketserver.TCPServer(("127.0.0.1", 3000), H)`,
		`type("S", (socketserver.TCPServer,), {"address_family": socket.AF_INET6})(("::1", 3000), H)`, 1)
	env := testEnv(t)
	namespace(t, bin, env, "v6", "--inbound", fmt.Sprintf("127.0.0.1:%d:3000", port))
	command := exec.CommandContext(ctx, bin, "exec", "v6", "--", "python3", "-c", "import socket\n"+serveIPv6, "v6")
	command.Env = env
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = command.Process.Kill(); _ = command.Wait() })
	waitFor(t, fmt.Sprintf("http://127.0.0.1:%d", port), "v6")
}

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

// With --outbound host the command reaches the host at the gateway and at localhost, where its own
// listeners come first. Without it, it reaches neither.
func TestOutboundToTheHost(t *testing.T) {
	bin := build(t)
	python(t)

	listen := func(reply string) int {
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
	tcpPort, shadowed := listen("tcp"), listen("host")

	udp, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer udp.Close()
	go func() {
		buffer := make([]byte, 100)
		for {
			n, from, err := udp.ReadFrom(buffer)
			if err != nil {
				return
			}
			_, _ = udp.WriteTo(append([]byte("udp-"), buffer[:n]...), from)
		}
	}()
	udpPort := udp.LocalAddr().(*net.UDPAddr).Port

	env := testEnv(t)
	runs := 0
	run := func(outbound ...string) map[string]string {
		runs++
		name := fmt.Sprintf("outbound-%d", runs)
		var args []string
		for _, e := range outbound {
			args = append(args, "--outbound", e)
		}
		namespace(t, bin, env, name, args...)
		command := exec.Command(bin, "exec", name, "--", "python3", "-c", connect, "192.168.127.1",
			fmt.Sprint(tcpPort), fmt.Sprint(udpPort), fmt.Sprint(shadowed))
		command.Env = env
		out, err := command.Output()
		if err != nil {
			t.Fatalf("%v: %s", err, out)
		}

		got := map[string]string{}
		scanner := bufio.NewScanner(strings.NewReader(string(out)))
		for scanner.Scan() {
			if key, value, ok := strings.Cut(scanner.Text(), " "); ok {
				got[key] = value
			}
		}
		return got
	}

	tests := []struct {
		outbound []string
		want     map[string]string
	}{
		{[]string{"host"}, map[string]string{
			"gateway-tcp": "tcp",
			"gateway-udp": "udp-ping",
			"localhost":   "tcp",
			"shadowed":    "inside",
		}},
		{[]string{"internet"}, map[string]string{
			"gateway-tcp": "error: ConnectionRefusedError",
			"gateway-udp": "error: TimeoutError",
			"localhost":   "error: ConnectionRefusedError",
			"shadowed":    "inside",
		}},
		{nil, map[string]string{
			"gateway-tcp": "error: ConnectionRefusedError",
			"localhost":   "error: ConnectionRefusedError",
			"shadowed":    "inside",
		}},
	}

	for _, test := range tests {
		got := run(test.outbound...)
		for key, value := range test.want {
			if got[key] != value {
				t.Errorf("--outbound %v: %s = %q, want %q", test.outbound, key, got[key], value)
			}
		}
	}
}

// The command's exit code comes back, and processes it left behind end when the namespace is
// deleted.
func TestExitCodeAndCleanup(t *testing.T) {
	bin := build(t)

	env := testEnv(t)
	namespace(t, bin, env, "exit")
	marker := fmt.Sprintf("%d.%d", 300, time.Now().UnixNano()%1000)
	command := exec.Command(bin, "exec", "exit", "--", "sh", "-c", "sleep "+marker+" & exit 7")
	command.Env = env
	err := command.Run()
	if command.ProcessState.ExitCode() != 7 {
		t.Fatalf("exit code %d (%v), want 7", command.ProcessState.ExitCode(), err)
	}

	remove := exec.Command(bin, "delete", "exit")
	remove.Env = env
	if out, err := remove.CombinedOutput(); err != nil {
		t.Fatalf("delete: %v: %s", err, out)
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

// Interrupting one exec ends its command with exit status 130, and leaves the namespace and its
// other commands running.
func TestExecSignal(t *testing.T) {
	bin := build(t)

	env := testEnv(t)
	namespace(t, bin, env, "signal")

	interrupted := exec.Command(bin, "exec", "signal", "--", "sleep", "60")
	interrupted.Env = env
	other := exec.Command(bin, "exec", "signal", "--", "sh", "-c", "sleep 2; echo done")
	other.Env = env
	var out strings.Builder
	other.Stdout = &out
	for _, command := range []*exec.Cmd{interrupted, other} {
		if err := command.Start(); err != nil {
			t.Fatal(err)
		}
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

const probe = `
import socket, sys
try:
    s = socket.create_connection(("127.0.0.1", int(sys.argv[1])), timeout=3)
    sys.exit(0 if s.recv(100) == b"host" else 1)
except OSError:
    sys.exit(1)
`

// A namespace created on its own runs commands with exec, changes its routes while it
// runs, and takes everything in it with it when it's deleted.
func TestLifecycle(t *testing.T) {
	bin := build(t)
	python(t)
	if _, err := exec.LookPath("curl"); err != nil {
		t.Skip("needs curl")
	}

	env := testEnv(t)
	run := func(args ...string) (string, int) {
		t.Helper()
		command := exec.Command(bin, args...)
		command.Env = env
		var stderr strings.Builder
		command.Stderr = &stderr
		out, err := command.Output()
		if err != nil && command.ProcessState == nil {
			t.Fatalf("%v: %v", args, err)
		}
		if command.ProcessState.ExitCode() == 125 {
			t.Logf("%v: %s", args, stderr.String())
		}
		return string(out), command.ProcessState.ExitCode()
	}
	hostPorts := func(out string) []int {
		t.Helper()
		var namespace struct {
			Status struct {
				Routes []struct {
					FromHost *struct {
						ExternalPort int `json:"external_port"`
					} `json:"from_host"`
				} `json:"routes"`
			} `json:"status"`
		}
		if err := json.Unmarshal([]byte(out), &namespace); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
		var ports []int
		for _, route := range namespace.Status.Routes {
			if route.FromHost != nil {
				ports = append(ports, route.FromHost.ExternalPort)
			}
		}
		return ports
	}

	inbound := []string{"--inbound", "127.0.0.1:0:3000"}
	configure := func(args ...string) (string, int) {
		return run(append(append([]string{"configure", "web"}, inbound...), args...)...)
	}

	out, code := configure()
	if code != 0 {
		t.Fatalf("configure exited %d", code)
	}
	t.Cleanup(func() { run("delete", "web") })
	first := hostPorts(out)
	if len(first) != 1 {
		t.Fatalf("configure gave inbound routes on %v, want one", first)
	}

	server := exec.Command(bin, "exec", "web", "--", "python3", "-c", serve, "web")
	server.Env = env
	if err := server.Start(); err != nil {
		t.Fatal(err)
	}
	served := make(chan struct{})
	go func() { _ = server.Wait(); close(served) }()
	waitFor(t, fmt.Sprintf("http://127.0.0.1:%d", first[0]), "web")

	if _, code := run("exec", "web", "--", "sh", "-c", "exit 3"); code != 3 {
		t.Errorf("exec exit 3 exited %d", code)
	}

	// Configuring it again with the same routes changes nothing, and keeps its host port.
	if out, _ := configure(); fmt.Sprint(hostPorts(out)) != fmt.Sprint(first) {
		t.Errorf("configuring again changed the inbound routes from %v to %v", first, hostPorts(out))
	}

	// Routes to the host follow configure.
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			_, _ = c.Write([]byte("host"))
			c.Close()
		}
	}()
	hostPort := fmt.Sprint(l.Addr().(*net.TCPAddr).Port)
	reachesOn := func(port string) bool {
		_, code := run("exec", "web", "--", "python3", "-c", probe, port)
		return code == 0
	}
	reaches := func() bool { return reachesOn(hostPort) }
	if reaches() {
		t.Error("reached the host's localhost without a route to it")
	}
	if _, code := configure("--outbound", "host"); code != 0 {
		t.Fatalf("configure --outbound host exited %d", code)
	}
	if !reaches() {
		t.Error("didn't reach the host's localhost with a route to it")
	}
	if _, code := configure("--overwrite"); code != 0 {
		t.Fatalf("configure --overwrite without --outbound host exited %d", code)
	}
	if reaches() {
		t.Error("reached the host's localhost after its route was removed")
	}

	// A route with a port reaches the host on that port only, mapped to its host port.
	if _, code := configure("--outbound", "host:"+hostPort+":5432"); code != 0 {
		t.Fatalf("configure --outbound host:%s:5432 exited %d", hostPort, code)
	}
	if !reachesOn("5432") {
		t.Error("localhost:5432 didn't reach the host's port it maps to")
	}
	if reaches() {
		t.Error("reached a host port no route names")
	}
	if _, code := configure("--overwrite"); code != 0 {
		t.Fatalf("configure --overwrite without --outbound host exited %d", code)
	}

	// An inbound route added at runtime reaches the command, and the first keeps its host port.
	out, _ = configure("--inbound", "0:3000")
	both := hostPorts(out)
	if len(both) != 2 || !strings.Contains(fmt.Sprint(both), fmt.Sprint(first[0])) {
		t.Fatalf("after adding a route: %v, want two including %d", both, first[0])
	}
	for _, port := range both {
		waitFor(t, fmt.Sprintf("http://127.0.0.1:%d", port), "web")
	}

	if out, _ := run("list"); !strings.Contains(out, "web") {
		t.Errorf("list = %q, want web in it", out)
	}

	if _, code := run("delete", "web"); code != 0 {
		t.Fatalf("delete exited %d", code)
	}
	select {
	case <-served:
	case <-time.After(5 * time.Second):
		t.Error("the command exec started outlived delete")
	}
	if _, code := run("get", "web"); code == 0 {
		t.Error("get found web after delete")
	}
}
