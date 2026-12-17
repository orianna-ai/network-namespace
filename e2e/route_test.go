//go:build linux

package e2e

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/orianna-ai/network-namespace/internal/api"
)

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

	if namespace.Routes["from-host-3000"].FromHost.ExternalIP != "" {
		t.Errorf("routes show an external_ip the route didn't give")
	}

	if ip := namespace.Status.Routes["from-host-3000"][0].FromHost.ExternalIP; ip != "127.0.0.1" {
		t.Errorf("from-host listens on %q, want 127.0.0.1", ip)
	}
}

// TestRouteFromHost checks that adding a route the namespace has again changes nothing, and that a
// route from the host of another name added while a command runs reaches it too, while the first
// keeps its host port.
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

	c.route("web", picked)

	if got := inboundPorts(t, c.get("web")); !slices.Equal(got, first) {
		t.Errorf("adding the route again changed the inbound routes from %v to %v", first, got)
	}

	c.route("web", "from-host --name second --internal-port 3000")

	both := inboundPorts(t, c.get("web"))
	if len(both) != 2 || !slices.Contains(both, first[0]) {
		t.Fatalf("after adding a route: %v, want two including %d", both, first[0])
	}

	for _, port := range both {
		waitFor(t, fmt.Sprintf("http://127.0.0.1:%d", port), "web")
	}
}

// TestFromHostEveryPort checks that a from-host route for every port forwards each port that
// listens inside, on the host port status.routes shows as soon as wait sees it; that a host port
// closes once its port stops listening; and that a route for one port takes that port over.
func TestFromHostEveryPort(t *testing.T) {
	c := newCLI(t)
	needs(t, "python3", "curl")

	c.namespace("auto", "from-host")

	first, second := freePort(t), freePort(t)
	stopped := c.start("exec", "auto", "--", "python3", "-c", boot, "first", strconv.Itoa(first))
	c.start("exec", "auto", "--", "python3", "-c", boot, "second", strconv.Itoa(second))
	waitListening(t, c, "auto", first, second)

	forwarded := hostPorts(t, c.get("auto"), "from-host")
	for port, reply := range map[int]string{first: "first", second: "second"} {
		if forwarded[port] == 0 {
			t.Fatalf("status.routes forward %v, want port %d", forwarded, port)
		}

		waitFor(t, fmt.Sprintf("http://127.0.0.1:%d", forwarded[port]), reply)
	}

	_ = stopped.Process.Kill()

	closed := func() bool {
		_, err := get(fmt.Sprintf("http://127.0.0.1:%d", forwarded[first]))
		return err != nil
	}

	if !eventually(closed, 10*time.Second) {
		t.Errorf("host port %d still answers after port %d stopped", forwarded[first], first)
	}

	if got := hostPorts(t, c.get("auto"), "from-host"); got[first] != 0 {
		t.Errorf("status.routes forward %v after port %d stopped, want it gone", got, first)
	}

	if code := c.route("auto", fmt.Sprintf("from-host --internal-port %d", second)); code != 0 {
		t.Fatalf("route for port %d exited %d", second, code)
	}

	out := c.get("auto")
	if got := hostPorts(t, out, "from-host"); len(got) != 0 {
		t.Errorf("from-host forwards %v with a route for port %d, want none", got, second)
	}

	own := hostPorts(t, out, fmt.Sprintf("from-host-%d", second))[second]
	waitFor(t, fmt.Sprintf("http://127.0.0.1:%d", own), "second")
}

// TestFromHostEveryPortFromOneHostPort checks that a from-host route for every port refuses
// --external-port, as it takes a host port for each.
func TestFromHostEveryPortFromOneHostPort(t *testing.T) {
	c := newCLI(t)
	c.namespace("one")

	_, stderr, code := c.runWithStderr("route", "one", "from-host", "--external-port", "8080")
	if want := "--external-port needs --internal-port"; code != 125 ||
		!strings.Contains(stderr, want) {
		t.Errorf("from-host --external-port alone exited %d: %q, want %q", code, stderr, want)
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

// TestToHostSkipsOtherNamespacesPorts checks that a route to the host doesn't reach a host port
// another namespace forwards into its own commands, at the gateway or at 127.0.0.1, even when a
// route names it, while it still reaches the host's own listeners.
func TestToHostSkipsOtherNamespacesPorts(t *testing.T) {
	c := newCLI(t)
	needs(t, "python3")

	out := c.namespace("b", "from-host --internal-port 3000")
	c.start("exec", "b", "--", "python3", "-c", replyInside, "b")
	waitListening(t, c, "b", 3000)

	forwarded := hostPorts(t, out, "from-host-3000")[3000]
	if got := readFrom(fmt.Sprintf("127.0.0.1:%d", forwarded)); got != "b" {
		t.Fatalf("b's host port %d answered %q on the host, want %q", forwarded, got, "b")
	}

	host := listenOnHost(t, "host")
	named := fmt.Sprintf("to-host --internal-port 5432 --external-port %d", forwarded)
	c.namespace("a", "to-host", named)

	tests := []struct {
		name    string
		address string
		port    int
		want    string
	}{
		{"b's port at the gateway", "192.168.127.1", forwarded, "error: ConnectionRefusedError"},
		{"b's port at localhost", "127.0.0.1", forwarded, "error: ConnectionRefusedError"},
		{"a route naming b's port", "127.0.0.1", 5432, "error: ConnectionRefusedError"},
		{"the host's port at the gateway", "192.168.127.1", host, "host"},
		{"the host's port at localhost", "127.0.0.1", host, "host"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got, _ := c.with(t).run("exec", "a", "--", "python3", "-c", printReply, test.address,
				strconv.Itoa(test.port))
			if got = strings.TrimSpace(got); got != test.want {
				t.Errorf("%s:%d answered %q, want %q", test.address, test.port, got, test.want)
			}
		})
	}
}

// replyInside is a Python program that answers every connection to 127.0.0.1:3000 with its
// argument.
const replyInside = `
import socket, sys
s = socket.socket()
s.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
s.bind(("127.0.0.1", 3000))
s.listen()
while True:
    c, _ = s.accept()
    c.sendall(sys.argv[1].encode())
    c.close()
`

// printReply is a Python program that connects to the address and port it's given and prints what
// it reads, or the error.
const printReply = `
import socket, sys
try:
    s = socket.create_connection((sys.argv[1], int(sys.argv[2])), timeout=3)
    print(s.recv(100).decode())
except OSError as e:
    print("error: %s" % type(e).__name__)
`

// readFrom is what a connection to `address` on the host reads, or "" if it fails.
func readFrom(address string) string {
	conn, err := net.DialTimeout("tcp", address, 3*time.Second)
	if err != nil {
		return ""
	}
	defer conn.Close()

	data, _ := io.ReadAll(conn)

	return string(data)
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

	c.route("web", "--remove to-host")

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

// TestToHostReachesANewListener checks that with a route to one port on the host, a command that
// connects to 127.0.0.1 on a port it has only just started to listen on reaches its own listener,
// before the helper has seen the port and while the connection still goes out to the daemon.
func TestToHostReachesANewListener(t *testing.T) {
	c := newCLI(t)
	needs(t, "python3")

	c.namespace("web", "to-host --internal-port 5432")

	out, code := c.run("exec", "web", "--", "python3", "-c", listenThenConnect)
	if code != 0 || strings.TrimSpace(out) != "inside" {
		t.Errorf("exec printed %q and exited %d, want \"inside\" and 0", out, code)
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

	if code := c.route("pod", "to-host"); code != 0 {
		t.Fatal("couldn't add a route to the host")
	}

	if _, code := c.run("exec", "pod", "--", "python3", "-c", probe, hostPort); code != 0 {
		t.Error("didn't reach the host's localhost with a route to it")
	}
}

// TestRouteRemove checks that --remove removes the routes it names, and that a name no route has
// is an error that names it and removes nothing.
func TestRouteRemove(t *testing.T) {
	c := newCLI(t)

	c.namespace(
		"web",
		"from-host --internal-port 3000",
		"to-internet",
		"to-host --internal-port 5432",
	)

	_, stderr, code := c.runWithStderr("route", "web", "--remove", "to-internet", "--remove",
		"cache")
	if code != 125 || !strings.Contains(stderr, "no route is named cache") {
		t.Errorf("removing a route the namespace hasn't exited %d: %q", code, stderr)
	}

	if code := c.route("web", "--remove from-host-3000 --remove to-internet"); code != 0 {
		t.Errorf("route web --remove exited %d", code)
	}

	out, _ := c.run("get", "web")
	if strings.Contains(out, "from_host") || strings.Contains(out, "to_internet") ||
		!strings.Contains(out, `"to-host-5432"`) {
		t.Errorf("get web = %s, want only the route to the host", out)
	}
}

// TestRouteName checks that route names a route after its kind and port without --name, and
// --name's name with it, and that a route of a name the namespace has replaces it whole.
func TestRouteName(t *testing.T) {
	c := newCLI(t)
	c.namespace("web", "to-internet --blocked-domain example.com")

	c.route("web", "to-internet --name api --external-port 443")
	c.route("web", "to-internet --blocked-cidr 1.1.1.1")

	var namespace api.Namespace
	if err := json.Unmarshal([]byte(c.get("web")), &namespace); err != nil {
		t.Fatal(err)
	}

	if names := namespace.RouteNames(); !slices.Equal(names, []string{"api", "to-internet"}) {
		t.Errorf("routes named %q, want api and to-internet", names)
	}

	if domains := namespace.Routes["to-internet"].ToInternet.BlockedDomains; domains != nil {
		t.Errorf("to-internet blocks %q after it was replaced, want none", domains)
	}

	if port := namespace.Routes["api"].ToInternet.ExternalPort; port != 443 {
		t.Errorf("api reaches port %d, want 443", port)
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

// TestRouteOnPickedPort checks that a route from the host on the host port a route of another
// name picked is refused, naming that route, and that a route of the same name on it replaces it.
func TestRouteOnPickedPort(t *testing.T) {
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

	_, stderr, code := c.runWithStderr(append([]string{"route", "picked"},
		strings.Fields(fromHost(ports[0], 4000))...)...)
	want := fmt.Sprintf("host port %d is taken by route from-host-3000", ports[0])

	if code != 125 || !strings.Contains(stderr, want) {
		t.Errorf("route on another route's picked port exited %d: %q, want %q", code, stderr, want)
	}

	if code := c.route("picked", fromHost(ports[0], 4000)+" --name from-host-3000"); code != 0 {
		t.Fatalf("route of the same name on the picked port exited %d", code)
	}

	if got := inboundPorts(t, c.get("picked")); !slices.Equal(got, ports) {
		t.Errorf("inbound routes on %v, want only %v", got, ports)
	}

	waitFor(t, fmt.Sprintf("http://127.0.0.1:%d", ports[0]), "four")
}

// TestRouteAllowedCIDR checks that --allowed-cidr takes a range out of a route to the internet's
// blocks as it runs, the part of a blocked range it covers, that routes show the route as given,
// and that only to-internet takes it.
func TestRouteAllowedCIDR(t *testing.T) {
	c := newCLI(t)
	c.namespace("cluster")

	code := c.route("cluster", "to-internet --allowed-cidr 10.0.0.0/8 "+
		"--allowed-cidr 192.168.1.0/24 --blocked-cidr 34.118.224.0/20")
	if code != 0 {
		t.Fatalf("route with --allowed-cidr exited %d", code)
	}

	var namespace api.Namespace
	if err := json.Unmarshal([]byte(c.get("cluster")), &namespace); err != nil {
		t.Fatal(err)
	}

	if given := namespace.Routes["to-internet"].String(); given != "to-internet "+
		"--blocked-cidr 34.118.224.0/20 --allowed-cidr 10.0.0.0/8 --allowed-cidr 192.168.1.0/24" {
		t.Errorf("routes show %q, want the route as given", given)
	}

	blocked := namespace.Status.Routes["to-internet"][0].ToInternet.BlockedCIDRs
	for _, cidr := range []string{"10.0.0.0/8", "192.168.0.0/16", "192.168.1.0/24"} {
		if slices.Contains(blocked, cidr) {
			t.Errorf("blocked_cidrs %q has %s, which --allowed-cidr allows", blocked, cidr)
		}
	}

	for _, cidr := range []string{"34.118.224.0/20", "192.168.0.0/24", "192.168.128.0/17"} {
		if !slices.Contains(blocked, cidr) {
			t.Errorf("blocked_cidrs %q lacks %s", blocked, cidr)
		}
	}

	_, stderr, code := c.runWithStderr("route", "cluster", "to-host", "--allowed-cidr",
		"10.0.0.0/8")
	if code != 125 || !strings.Contains(stderr, "to-host has no --allowed-cidr") {
		t.Errorf("to-host with --allowed-cidr exited %d: %q", code, stderr)
	}
}

// chunk is how much each iteration of a throughput benchmark moves: 1 MiB.
const chunk = 1 << 20

// serveForBenchmark is a Python TCP server on 127.0.0.1:3000 for the benchmarks of routes from
// the host. Given "stream", it sends zeros to each connection until the connection closes; given
// "reply", it sends "ok" and closes.
const serveForBenchmark = `
import socket, sys
server = socket.socket()
server.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
server.bind(("127.0.0.1", 3000))
server.listen(128)
zeros = bytes(1 << 20)
while True:
    conn, _ = server.accept()
    try:
        if sys.argv[1] == "stream":
            while True:
                conn.sendall(zeros)
        else:
            conn.sendall(b"ok")
    except OSError:
        pass
    finally:
        conn.close()
`

// dialForBenchmark is a Python TCP client for the benchmarks of routes to the host, which
// connects to the host's localhost on the port it's given. Given "stream", it reads one
// connection until it ends; given "reply", it connects, reads "ok" and closes, over and over.
const dialForBenchmark = `
import socket, sys
port = int(sys.argv[2])
if sys.argv[1] == "stream":
    conn = socket.create_connection(("127.0.0.1", port))
    buffer = bytearray(1 << 20)
    while conn.recv_into(buffer):
        pass
else:
    while True:
        conn = socket.create_connection(("127.0.0.1", port))
        conn.recv(2)
        conn.close()
`

// BenchmarkFromHost measures how fast the host reads from a command inside through a route from
// the host, over one connection.
func BenchmarkFromHost(b *testing.B) {
	conn, err := net.Dial("tcp", serveInside(b, "stream"))
	if err != nil {
		b.Fatal(err)
	}
	defer conn.Close()

	buffer := make([]byte, chunk)

	b.SetBytes(chunk)

	for b.Loop() {
		if _, err := io.ReadFull(conn, buffer); err != nil {
			b.Fatal(err)
		}
	}
}

// BenchmarkFromHostConnect measures a new connection from the host to a command inside through a
// route from the host, until the command's first reply.
func BenchmarkFromHostConnect(b *testing.B) {
	address := serveInside(b, "reply")

	for b.Loop() {
		if err := readReply(address); err != nil {
			b.Fatal(err)
		}
	}
}

// BenchmarkToHost measures how fast a command inside reads from the host's localhost through a
// route to the host, over one connection.
func BenchmarkToHost(b *testing.B) {
	conn := acceptFromInside(b, "stream")
	zeros := make([]byte, chunk)

	b.SetBytes(chunk)

	for b.Loop() {
		if _, err := conn.Write(zeros); err != nil {
			b.Fatal(err)
		}
	}
}

// BenchmarkToHostConnect measures a new connection from a command inside to the host's localhost
// through a route to the host, from when the host accepts it until it's answered.
func BenchmarkToHostConnect(b *testing.B) {
	listener := listenForInside(b, "reply")

	for b.Loop() {
		conn, err := listener.Accept()
		if err != nil {
			b.Fatal(err)
		}

		_, _ = conn.Write([]byte("ok"))
		conn.Close()
	}
}

// serveInside starts serveForBenchmark in `mode` inside a namespace with a route from the host,
// waits until it answers, and returns the host address that reaches it.
func serveInside(b *testing.B, mode string) string {
	b.Helper()

	c := newCLI(b)
	needs(b, "python3")

	out := c.namespace("bench", "from-host --external-ip 127.0.0.1 --internal-port 3000")
	address := fmt.Sprintf("127.0.0.1:%d", inboundPorts(b, out)[0])

	c.start("exec", "bench", "--", "python3", "-c", serveForBenchmark, mode)

	if !eventually(func() bool { return readReply(address) == nil }, 10*time.Second) {
		b.Fatalf("nothing answered on %s", address)
	}

	return address
}

// readReply connects to `address`, reads two bytes and closes the connection.
func readReply(address string) error {
	conn, err := net.DialTimeout("tcp", address, time.Second)
	if err != nil {
		return err
	}
	defer conn.Close()

	_ = conn.SetReadDeadline(time.Now().Add(time.Second))

	_, err = io.ReadFull(conn, make([]byte, 2))

	return err
}

// listenForInside listens on the host's localhost and starts dialForBenchmark in `mode` inside a
// namespace with a route to the host, connecting to that listener, which it returns.
func listenForInside(b *testing.B, mode string) net.Listener {
	b.Helper()

	c := newCLI(b)
	needs(b, "python3")

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		b.Fatal(err)
	}

	b.Cleanup(func() { listener.Close() })

	port := listener.Addr().(*net.TCPAddr).Port

	c.namespace("bench", "to-host")
	c.start("exec", "bench", "--", "python3", "-c", dialForBenchmark, mode, strconv.Itoa(port))

	return listener
}

// acceptFromInside starts dialForBenchmark in `mode` and returns the first connection it makes,
// which it closes when the benchmark ends.
func acceptFromInside(b *testing.B, mode string) net.Conn {
	b.Helper()

	listener := listenForInside(b, mode)
	_ = listener.(*net.TCPListener).SetDeadline(time.Now().Add(10 * time.Second))

	conn, err := listener.Accept()
	if err != nil {
		b.Fatal(err)
	}

	b.Cleanup(func() { conn.Close() })

	return conn
}

// TestRoutePrintsNothing checks that route prints nothing on success, whether it adds, replaces
// or removes routes, and that get then shows the change.
func TestRoutePrintsNothing(t *testing.T) {
	c := newCLI(t)
	c.namespace("quiet")

	tests := []struct {
		name  string
		route string
		want  []string
	}{
		{"an added route", "to-host", []string{"to-host"}},
		{"a replaced route", "to-host --name to-host --internal-port 5432", []string{"to-host"}},
		{"another added route", "to-internet", []string{"to-host", "to-internet"}},
		{"a removal", "--remove to-host", []string{"to-internet"}},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			c := c.with(t)

			args := append([]string{"route", "quiet"}, strings.Fields(test.route)...)
			if out, stderr, code := c.runWithStderr(args...); code != 0 || out != "" ||
				stderr != "" {
				t.Errorf("route exited %d with stdout %q and stderr %q, want 0 and nothing",
					code, out, stderr)
			}

			var namespace api.Namespace
			if err := json.Unmarshal([]byte(c.get("quiet")), &namespace); err != nil {
				t.Fatal(err)
			}

			if names := namespace.RouteNames(); !slices.Equal(names, test.want) {
				t.Errorf("routes named %q, want %q", names, test.want)
			}
		})
	}
}
