package main

import (
	"encoding/json"
	"net"
	"os/exec"
	"strings"
	"testing"
	"time"
)

// serve is a Python HTTP server on 127.0.0.1:3000 that answers every GET with its first argument.
const serve = `
import http.server, socketserver, sys
class H(http.server.BaseHTTPRequestHandler):
    def do_GET(self):
        self.send_response(200); self.end_headers(); self.wfile.write(sys.argv[1].encode())
    def log_message(self, *args): pass
socketserver.TCPServer(("127.0.0.1", 3000), H).serve_forever()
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

// outboundArgs is an --outbound flag for each of `routes`.
func outboundArgs(routes []string) []string {
	var args []string
	for _, route := range routes {
		args = append(args, "--outbound", route)
	}

	return args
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
