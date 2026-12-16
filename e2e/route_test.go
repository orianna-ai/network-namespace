//go:build linux

package e2e

import (
	"context"
	"encoding/json"
	"fmt"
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

	if ip := namespace.Routes["from-host-3000"].FromHost.ExternalIP; ip != "127.0.0.1" {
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

	out, _ := c.route("web", picked)
	if got := inboundPorts(t, out); !slices.Equal(got, first) {
		t.Errorf("adding the route again changed the inbound routes from %v to %v", first, got)
	}

	out, _ = c.route("web", "from-host --name second --internal-port 3000")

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

	if _, code := c.route("pod", "to-host"); code != 0 {
		t.Fatal("couldn't add a route to the host")
	}

	if _, code := c.run("exec", "pod", "--", "python3", "-c", probe, hostPort); code != 0 {
		t.Error("didn't reach the host's localhost with a route to it")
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

	if _, code := c.route("web", "--remove from-host-3000 --remove to-internet"); code != 0 {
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
	out, _ := c.route("web", "to-internet --blocked-cidr 1.1.1.1")

	var namespace api.Namespace
	if err := json.Unmarshal([]byte(out), &namespace); err != nil {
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

// TestRouteFile checks that route -f adds a file's routes, and that -f doesn't go with a KIND,
// --name or --remove.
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
			"adding", []string{"-f", "-"}, `{"routes": {"web": {"to_internet": {}}}}`, 0,
			[]string{"to_host", "to_internet"},
		},
		{"another name", []string{"-f", "-"}, `{"name": "api", "routes": {}}`, 125, nil},
		{"with a kind", []string{"to-internet", "-f", "-"}, `{"routes": {}}`, 125, nil},
		{"with --name", []string{"-f", "-", "--name", "a"}, `{"routes": {}}`, 125, nil},
		{"with --remove", []string{"-f", "-", "--remove", "a"}, `{"routes": {}}`, 125, nil},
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

	out, code := c.route("picked", fromHost(ports[0], 4000)+" --name from-host-3000")
	if code != 0 {
		t.Fatalf("route of the same name on the picked port exited %d", code)
	}

	if got := inboundPorts(t, out); !slices.Equal(got, ports) {
		t.Errorf("inbound routes on %v, want only %v", got, ports)
	}

	waitFor(t, fmt.Sprintf("http://127.0.0.1:%d", ports[0]), "four")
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
