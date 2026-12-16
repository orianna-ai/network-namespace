package shim

import (
	"fmt"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/orianna-ai/network-namespace/internal/paths"
)

// These tests load the library into Python, as exec would, with a namespace of their own. They
// need an lo0 alias besides 127.0.0.1, as `sudo ifconfig lo0 alias 127.0.0.2 up` adds, python3,
// and the Xcode Command Line Tools.

// connect prints what the first argument, a port on localhost, sends, or "refused".
const connect = `import socket, sys
try:
    print(socket.create_connection((sys.argv[1], int(sys.argv[2])), timeout=2).recv(16).decode())
except OSError:
    print("refused")`

// bind binds a listener to the first argument, prints the address it reports and its port, and
// waits for a line on stdin.
const bind = `import socket, sys
s = socket.socket(socket.AF_INET6 if ":" in sys.argv[1] else socket.AF_INET)
s.bind((sys.argv[1], 0)); s.listen()
print(s.getsockname()[0], s.getsockname()[1], flush=True)
sys.stdin.readline()`

// TestLibraryBinds checks that a bind on localhost or every address lands on the namespace's
// address, and that the command still sees the address it asked for.
func TestLibraryBinds(t *testing.T) {
	ns := newNamespace(t, "")

	tests := []struct {
		name    string
		address string
	}{
		{name: "IPv4 localhost", address: "127.0.0.1"},
		{name: "IPv4 every address", address: "0.0.0.0"},
		{name: "IPv6 localhost", address: "::1"},
		{name: "IPv6 every address", address: "::"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			name, port := ns.bind(t, test.address)
			if name != test.address {
				t.Errorf("getsockname = %s, want %s", name, test.address)
			}

			conn, err := net.Dial("tcp", netip.AddrPortFrom(ns.ip, port).String())
			if err != nil {
				t.Fatalf("nothing listens on the namespace's address: %v", err)
			}

			conn.Close()
		})
	}
}

// TestLibraryConnects checks where a connection to localhost goes: to the namespace's listener,
// else to the host's with a route to the host, else nowhere; and that a route to the internet
// refuses the ranges it blocks.
func TestLibraryConnects(t *testing.T) {
	port := freePort(t)
	serve(t, netip.AddrPortFrom(netip.MustParseAddr("127.0.0.1"), port), "host")

	tests := []struct {
		name   string
		routes string
		inside bool
		to     string
		want   string
	}{
		{name: "the namespace's listener", inside: true, to: "localhost", want: "inside"},
		{name: "the host, without a route", to: "localhost", want: "refused"},
		{name: "the host, with a route", routes: "host 0 0\n", to: "localhost", want: "host"},
		{name: "the host on IPv6", routes: "host 0 0\n", to: "::1", want: "refused"},
		{name: "another port of the host", routes: "host 1 1\n", to: "localhost", want: "refused"},
		{name: "a blocked range", routes: "internet 0\nblocked 10.0.0.0/8\n", to: "10.1.2.3",
			want: "refused"},
		{name: "the internet, without a route", to: "192.0.2.1", want: "refused"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			ns := newNamespace(t, test.routes)
			if test.inside {
				serve(t, netip.AddrPortFrom(ns.ip, port), "inside")
			}

			out := ns.run(t, "python3", "-c", connect, test.to, strconv.Itoa(int(port)))
			if out != test.want {
				t.Errorf("connect to %s:%d printed %q, want %q", test.to, port, out, test.want)
			}
		})
	}
}

// clearEnv runs the Python program its first argument gives with nothing in its environment but
// PATH.
const clearEnv = `import os, sys
os.execvpe("python3", ["python3", "-c", sys.argv[1]], {"PATH": os.environ["PATH"]})`

// TestLibraryStaysInChildren checks that commands started through shells and env keep the
// library, which macOS strips from programs under /bin where System Integrity Protection is on.
func TestLibraryStaysInChildren(t *testing.T) {
	ns := newNamespace(t, "")
	probe := `import os; print(os.environ.get("NETWORK_NAMESPACE_SHIM_PATH") == ` +
		`os.environ.get("DYLD_INSERT_LIBRARIES"))`

	tests := []struct {
		name    string
		command []string
	}{
		{name: "sh -c", command: []string{"/bin/sh", "-c", `python3 -c "$0"`, probe}},
		{name: "bash -lc", command: []string{"/bin/bash", "-lc", `python3 -c "$0"`, probe}},
		{name: "zsh -c", command: []string{"/bin/zsh", "-c", `python3 -c "$0"`, probe}},
		{name: "a cleared environment", command: []string{"python3", "-c", clearEnv, probe}},
		{name: "env", command: []string{"/usr/bin/env", "A=1", "python3", "-c", probe}},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if out := ns.run(t, test.command...); out != "True" {
				t.Errorf("%q printed %q, want True", test.command, out)
			}
		})
	}
}

// namespace is a namespace's folder and address, with the library built.
type namespace struct {
	// ip is the namespace's loopback address.
	ip netip.Addr

	// env is the environment of its commands.
	env []string
}

// newNamespace builds the library and returns a namespace with `routes`, as the library reads
// them, at an lo0 alias. It skips the test without one, or without python3.
func newNamespace(t *testing.T, routes string) namespace {
	t.Helper()

	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("needs python3")
	}

	ip := alias(t)
	root := t.TempDir()
	dir := filepath.Join(root, "web")

	for _, sub := range []string{"pids", "listening_ports"} {
		if err := os.MkdirAll(filepath.Join(dir, sub), 0o700); err != nil {
			t.Fatal(err)
		}
	}

	routesFile := filepath.Join(dir, "shim_routes.txt")
	if err := os.WriteFile(routesFile, []byte(routes), 0o600); err != nil {
		t.Fatal(err)
	}

	library, err := LibraryPath(paths.Root(root))
	if err != nil {
		t.Fatal(err)
	}

	env := Env(os.Environ(), Namespace{Name: "web", LoopbackIP: ip, Dir: dir}, library)

	return namespace{ip: ip, env: env}
}

// run runs `command` in the namespace, and returns what it printed, trimmed.
func (n namespace) run(t *testing.T, command ...string) string {
	t.Helper()

	cmd := exec.Command(command[0], command[1:]...)
	cmd.Env = n.env

	out, err := cmd.Output()
	if err != nil {
		t.Logf("%q: %v", command, err)
	}

	return strings.TrimSpace(string(out))
}

// bind starts a Python listener on `address` in the namespace, and returns the address it reports
// and its port. The listener closes when the test ends.
func (n namespace) bind(t *testing.T, address string) (string, uint16) {
	t.Helper()

	cmd := exec.Command("python3", "-c", bind, address)
	cmd.Env = n.env

	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}

	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}

	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { stdin.Close(); _ = cmd.Wait() })

	var name string

	var port uint16
	if _, err := fmt.Fscan(stdout, &name, &port); err != nil {
		t.Fatalf("read the listener's address: %v", err)
	}

	return name, port
}

// alias is an lo0 address besides 127.0.0.1. It skips the test without one.
func alias(t *testing.T) netip.Addr {
	t.Helper()

	lo0, err := net.InterfaceByName("lo0")
	if err != nil {
		t.Skip(err)
	}

	addrs, _ := lo0.Addrs()
	for _, addr := range addrs {
		prefix, err := netip.ParsePrefix(addr.String())
		if err == nil && prefix.Addr().Is4() && prefix.Addr() != netip.MustParseAddr("127.0.0.1") {
			return prefix.Addr()
		}
	}

	t.Skip("needs an lo0 alias, as sudo ifconfig lo0 alias 127.0.0.2 up adds")

	return netip.Addr{}
}

// serve writes `reply` to each connection to `address` until the test ends.
func serve(t *testing.T, address netip.AddrPort, reply string) {
	t.Helper()

	listener, err := net.Listen("tcp", address.String())
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { listener.Close() })

	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}

			_, _ = conn.Write([]byte(reply))
			conn.Close()
		}
	}()
}

// freePort is a TCP port nothing listens on at 127.0.0.1.
func freePort(t *testing.T) uint16 {
	t.Helper()

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()

	return uint16(listener.Addr().(*net.TCPAddr).Port)
}

// TestLibraryName checks that the library's name changes with its source and with the compiler,
// and only with them.
func TestLibraryName(t *testing.T) {
	base := libraryName([]byte("source"), []byte("clang 17"))

	tests := []struct {
		name     string
		source   string
		version  string
		wantSame bool
	}{
		{name: "the same", source: "source", version: "clang 17", wantSame: true},
		{name: "another source", source: "source 2", version: "clang 17"},
		{name: "another compiler", source: "source", version: "clang 18"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got := libraryName([]byte(test.source), []byte(test.version))
			if (got == base) != test.wantSame {
				t.Errorf("libraryName = %s, base %s: the same is %v, want %v", got, base,
					got == base, test.wantSame)
			}
		})
	}
}
