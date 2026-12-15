package main

import (
	"bufio"
	"context"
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

	probe := exec.Command(binary, "run", "--name", "probe-"+t.Name(), "--", "true")
	probe.Env = testEnv(t)
	if out, err := probe.CombinedOutput(); err != nil {
		t.Skipf("can't create namespaces here: %v: %s", err, out)
	}
	return binary
}

func testEnv(t *testing.T) []string {
	return append(os.Environ(), "XDG_RUNTIME_DIR="+t.TempDir())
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
		command := exec.CommandContext(ctx, bin, "run", "--name", name,
			"--ingress", fmt.Sprintf("127.0.0.1:%d:3000", port), "--", "python3", "-c", serve, name)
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

	status := exec.Command(bin, "status", "--name", "a")
	status.Env = env
	out, err := status.Output()
	if err != nil || !strings.Contains(strings.Join(strings.Fields(string(out)), ""), `"listening":[3000]`) {
		t.Errorf("status --name a = %s, %v; want listening on 3000", out, err)
	}
}

// A command listening only on ::1, as a dev server bound to "localhost" can, is reached too.
func TestIngressIPv6(t *testing.T) {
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
	command := exec.CommandContext(ctx, bin, "run", "--name", "v6",
		"--ingress", fmt.Sprintf("127.0.0.1:%d:3000", port), "--", "python3", "-c", "import socket\n"+serveIPv6, "v6")
	command.Env = testEnv(t)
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

// With --egress host the command reaches the host at the gateway and at localhost, where its own
// listeners come first. Without it, it reaches neither.
func TestEgressToTheHost(t *testing.T) {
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

	run := func(egress ...string) map[string]string {
		args := []string{"run"}
		for _, e := range egress {
			args = append(args, "--egress", e)
		}
		args = append(args, "--", "python3", "-c", connect, "192.168.127.1",
			fmt.Sprint(tcpPort), fmt.Sprint(udpPort), fmt.Sprint(shadowed))
		command := exec.Command(bin, args...)
		command.Env = testEnv(t)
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
		egress []string
		want   map[string]string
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
		got := run(test.egress...)
		for key, value := range test.want {
			if got[key] != value {
				t.Errorf("--egress %v: %s = %q, want %q", test.egress, key, got[key], value)
			}
		}
	}
}

// The command's exit code comes back, and processes it left behind end with it.
func TestExitCodeAndCleanup(t *testing.T) {
	bin := build(t)

	marker := fmt.Sprintf("%d.%d", 300, time.Now().UnixNano()%1000)
	command := exec.Command(bin, "run", "--", "sh", "-c", "sleep "+marker+" & exit 7")
	command.Env = testEnv(t)
	err := command.Run()
	if command.ProcessState.ExitCode() != 7 {
		t.Fatalf("exit code %d (%v), want 7", command.ProcessState.ExitCode(), err)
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
