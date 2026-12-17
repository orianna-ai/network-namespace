//go:build linux

package e2e

import (
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/orianna-ai/network-namespace/internal/api"
	"github.com/orianna-ai/network-namespace/internal/paths"
)

// These tests run the real binary, so they need what it needs from the kernel: unprivileged user
// and network namespaces and an openable /dev/net/tun. They skip where those aren't available.

// waitListening waits with the wait command until the namespace `name` shows each of `ports` in
// listening_ports.
func waitListening(t *testing.T, c cli, name string, ports ...int) {
	t.Helper()

	args := make([]string, 0, 4+2*len(ports))
	args = append(args, "wait", name, "--timeout", "10s")

	for _, port := range ports {
		args = append(args, "--listening-tcp-port", strconv.Itoa(port))
	}

	if _, stderr, code := c.runWithStderr(args...); code != 0 {
		t.Fatalf("wait for %v exited %d: %s", ports, code, stderr)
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
	t    testing.TB
	bin  string
	home string
	env  []string
}

// newCLI builds the binary, once for every test, and skips the test if it can't create a
// namespace here.
func newCLI(tb testing.TB) cli {
	tb.Helper()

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
		tb.Fatal(buildErr)
	}

	home := tb.TempDir()
	c := cli{t: tb, bin: binary, home: home, env: append(os.Environ(), "HOME="+home)}

	probe := c.command("create", "probe")
	if out, err := probe.CombinedOutput(); err != nil {
		tb.Skipf("can't create namespaces here: %v: %s", err, out)
	}

	_ = c.command("delete", "probe").Run()

	return c
}

// dir is where the binary keeps namespaces.
func (c cli) dir() paths.RootDir {
	return paths.RootDir(filepath.Join(c.home, ".network-namespace"))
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
// ends, and returns it as get prints it then.
func (c cli) namespace(name string, routes ...string) string {
	c.t.Helper()

	if _, code := c.run("create", name); code != 0 {
		c.t.Fatalf("create %s exited %d", name, code)
	}

	c.t.Cleanup(func() { _ = c.command("delete", name).Run() })

	for _, route := range routes {
		if code := c.route(name, route); code != 0 {
			c.t.Fatalf("route %s %s exited %d", name, route, code)
		}
	}

	return c.get(name)
}

// route runs route for the namespace `name` with `route`, its kind and flags, and returns its exit
// code.
func (c cli) route(name, route string) int {
	c.t.Helper()

	_, code := c.run(append([]string{"route", name}, strings.Fields(route)...)...)

	return code
}

// get returns the namespace `name` as get prints it, and fails the test if get fails.
func (c cli) get(name string) string {
	c.t.Helper()

	out, code := c.run("get", name)
	if code != 0 {
		c.t.Fatalf("get %s exited %d", name, code)
	}

	return out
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

// listenThenConnect is a Python program that listens on a free port on 127.0.0.1, connects to it
// at once, and prints what its listener sent, or the error.
const listenThenConnect = `
import socket
server = socket.socket()
server.bind(("127.0.0.1", 0))
server.listen()
try:
    client = socket.create_connection(server.getsockname(), timeout=3)
    accepted, _ = server.accept()
    accepted.sendall(b"inside")
    print(client.recv(100).decode())
except Exception as e:
    print("error: %s" % type(e).__name__)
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
func needs(tb testing.TB, programs ...string) {
	tb.Helper()

	for _, program := range programs {
		if _, err := exec.LookPath(program); err != nil {
			tb.Skipf("needs %s", program)
		}
	}
}

// needsCompose skips the test unless Docker Compose and a Docker daemon that answers are here.
func needsCompose(t *testing.T) {
	t.Helper()
	needs(t, "docker")

	for _, args := range [][]string{{"compose", "version"}, {"info"}} {
		if out, err := exec.Command("docker", args...).CombinedOutput(); err != nil {
			t.Skipf("needs docker %s to work: %v: %s", args[0], err, out)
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

// inboundPorts returns the host ports of the from-host routes running in a namespace as get prints
// it, sorted.
func inboundPorts(tb testing.TB, out string) []int {
	tb.Helper()

	var ports []int

	for _, routes := range runningRoutes(tb, out) {
		for _, route := range routes {
			if route.FromHost != nil {
				ports = append(ports, int(route.FromHost.ExternalPort))
			}
		}
	}

	slices.Sort(ports)

	return ports
}

// hostPorts returns the host port of each port inside that the from-host route named `route`
// carries, as status.routes shows them in a namespace as get prints it.
func hostPorts(tb testing.TB, out, route string) map[int]int {
	tb.Helper()

	ports := map[int]int{}

	for _, running := range runningRoutes(tb, out)[route] {
		if running.FromHost != nil {
			ports[int(running.FromHost.InternalPort)] = int(running.FromHost.ExternalPort)
		}
	}

	return ports
}

// runningRoutes returns status.routes, the routes each route runs by its name, of a namespace as
// get prints it.
func runningRoutes(tb testing.TB, out string) map[string][]api.Route {
	tb.Helper()

	var namespace api.Namespace
	if err := json.Unmarshal([]byte(out), &namespace); err != nil || namespace.Status == nil {
		tb.Fatalf("%v: %s", err, out)
	}

	return namespace.Status.Routes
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
