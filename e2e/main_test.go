//go:build linux

package e2e

import (
	"encoding/json"
	"net"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// These tests run the real binary, so they need what it needs from the kernel: unprivileged user
// and network namespaces and an openable /dev/net/tun. They skip where those aren't available.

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

// dir is where the binary keeps namespaces.
func (c cli) dir() string {
	return filepath.Join(c.home, ".network-namespace")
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
