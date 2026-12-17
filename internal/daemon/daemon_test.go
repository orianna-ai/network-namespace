//go:build linux

package daemon

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/net/dns/dnsmessage"

	"github.com/orianna-ai/network-namespace/internal/api"
	"github.com/orianna-ai/network-namespace/internal/firewall"
	"github.com/orianna-ai/network-namespace/internal/netns"
	"github.com/orianna-ai/network-namespace/internal/paths"
	"github.com/orianna-ai/network-namespace/internal/sockdiag"
)

// TestMain runs the test binary as the namespace's helper when netns starts it as one.
func TestMain(m *testing.M) {
	if len(os.Args) == 3 && os.Args[1] == netns.HelperCommand {
		os.Exit(netns.RunHelper(os.Args[2]))
	}

	os.Exit(m.Run())
}

// TestChangeAfterClose checks that the routes can't change once the namespace has begun to end,
// so a change that races a delete reopens no port.
func TestChangeAfterClose(t *testing.T) {
	fromHost := api.Route{FromHost: &api.FromHost{InternalPort: 80}}

	tests := []struct {
		name   string
		change func(d *Daemon) error
	}{
		{
			name: "replace",
			change: func(d *Daemon) error {
				return d.replace(api.NamespaceSpec{Routes: map[string]api.Route{"web": fromHost}})
			},
		},
		{
			name: "add",
			change: func(d *Daemon) error {
				return d.AddRoutes(api.NamespaceSpec{Routes: map[string]api.Route{"web": fromHost}})
			},
		},
		{
			name:   "remove",
			change: func(d *Daemon) error { return d.RemoveRoutes([]string{"web"}) },
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			spec := api.NamespaceSpec{Routes: map[string]api.Route{"web": fromHost}}

			d, err := Start(paths.RootDir(t.TempDir()), "closed", spec)
			if err != nil {
				t.Skipf("can't start a namespace here: %v", err)
			}

			d.Close()

			if err := test.change(d); !errors.Is(err, ErrClosed) {
				t.Errorf("change after Close: %v, want %v", err, ErrClosed)
			}
		})
	}
}

// TestChangeRoutesByName checks that adding a route replaces the route of its name whole, and
// that removing routes removes those named, or, if a name has no route, changes nothing.
func TestChangeRoutesByName(t *testing.T) {
	toHost := api.Route{ToHost: &api.ToHost{InternalPort: 5432, ExternalPort: 15432}}
	internet := api.Route{ToInternet: &api.ToInternet{BlockedCIDRs: []string{}}}

	tests := []struct {
		name    string
		change  func(d *Daemon) error
		wantErr error
		want    map[string]string
	}{
		{
			name: "adding a route of a name it has",
			change: func(d *Daemon) error {
				return d.AddRoutes(api.NamespaceSpec{Routes: map[string]api.Route{
					"db": {ToHost: &api.ToHost{InternalPort: 5432}},
				}})
			},
			want: map[string]string{"db": "to-host --internal-port 5432", "web": "to-internet"},
		},
		{
			name:   "removing a route",
			change: func(d *Daemon) error { return d.RemoveRoutes([]string{"db"}) },
			want:   map[string]string{"web": "to-internet"},
		},
		{
			name:    "removing a name it doesn't have",
			change:  func(d *Daemon) error { return d.RemoveRoutes([]string{"db", "cache"}) },
			wantErr: ErrNoRoute,
			want: map[string]string{
				"db":  "to-host --internal-port 5432 --external-port 15432",
				"web": "to-internet",
			},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			spec := api.NamespaceSpec{Routes: map[string]api.Route{"db": toHost, "web": internet}}

			d, err := Start(paths.RootDir(t.TempDir()), "named", spec)
			if err != nil {
				t.Skipf("can't start a namespace here: %v", err)
			}
			defer d.Close()

			if err := test.change(d); !errors.Is(err, test.wantErr) {
				t.Errorf("change: %v, want %v", err, test.wantErr)
			}

			got := map[string]string{}
			for name, route := range d.Get().Routes {
				got[name] = route.String()
			}

			if !maps.Equal(got, test.want) {
				t.Errorf("routes = %q, want %q", got, test.want)
			}
		})
	}
}

// TestAddRoutesChecksTheSpec checks that adding routes is refused, and changes nothing, when the
// spec they'd make is invalid, as with a second route to Docker, though each route is valid alone.
func TestAddRoutesChecksTheSpec(t *testing.T) {
	docker := func(port uint16) api.Route {
		return api.Route{
			ToDocker: &api.ToDocker{InternalPort: port, DockerHost: "unix:///none.sock"},
		}
	}

	tests := []struct {
		name    string
		routes  map[string]api.Route
		wantErr bool
		want    []string
	}{
		{
			name:   "a route to Docker in place of its own",
			routes: map[string]api.Route{"a": docker(2376)},
			want:   []string{"a"},
		},
		{
			name:    "a second route to Docker",
			routes:  map[string]api.Route{"b": docker(2376)},
			wantErr: true,
			want:    []string{"a"},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			spec := api.NamespaceSpec{Routes: map[string]api.Route{"a": docker(2375)}}

			d, err := Start(paths.RootDir(t.TempDir()), "checked", spec)
			if err != nil {
				t.Skipf("can't start a namespace here: %v", err)
			}
			defer d.Close()

			err = d.AddRoutes(api.NamespaceSpec{Routes: test.routes})
			if (err != nil) != test.wantErr {
				t.Errorf("AddRoutes: %v, want an error: %t", err, test.wantErr)
			}

			if got := d.Get().RouteNames(); !slices.Equal(got, test.want) {
				t.Errorf("routes = %q, want %q", got, test.want)
			}
		})
	}
}

// TestListeningPorts checks which ports status.listening_ports shows: every port listening inside,
// those forwarded to the namespace's containers too, but not the Docker API's.
func TestListeningPorts(t *testing.T) {
	loopback := netip.MustParseAddr("127.0.0.1")
	listeners := []sockdiag.Listener{
		{Address: loopback, Port: 3000},
		{Address: netip.IPv6Unspecified(), Port: 3000},
		{Address: loopback, Port: 5432},
		{Address: loopback, Port: 2375},
	}

	tests := []struct {
		name       string
		dockerPort uint16
		want       []uint16
	}{
		{name: "no-route-to-docker", dockerPort: 0, want: []uint16{2375, 3000, 5432}},
		{name: "route-to-docker", dockerPort: 2375, want: []uint16{3000, 5432}},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := listeningPorts(listeners, test.dockerPort); !slices.Equal(got, test.want) {
				t.Errorf("listeningPorts = %v, want %v", got, test.want)
			}
		})
	}
}

// TestInboundRoutes checks which host ports the from_host routes listen on: each route for a port,
// then one for each port listening inside on each route for every port, but for the ports a route
// for a port carries.
func TestInboundRoutes(t *testing.T) {
	everyPort := api.Route{FromHost: &api.FromHost{}}
	public := api.Route{FromHost: &api.FromHost{ExternalIP: "0.0.0.0"}}
	web := api.Route{FromHost: &api.FromHost{ExternalPort: 8080, InternalPort: 3000}}

	tests := []struct {
		name      string
		routes    map[string]api.Route
		ports     []uint16
		wantNames []string
		want      []api.FromHost
	}{
		{
			name:      "a route for a port",
			routes:    map[string]api.Route{"web": web},
			ports:     []uint16{3000, 9222},
			wantNames: []string{"web"},
			want:      []api.FromHost{*web.FromHost},
		},
		{
			name:   "a route for every port, with nothing listening",
			routes: map[string]api.Route{"all": everyPort},
		},
		{
			name:      "a route for every port",
			routes:    map[string]api.Route{"all": public},
			ports:     []uint16{3000, 9222},
			wantNames: []string{"all", "all"},
			want: []api.FromHost{
				{ExternalIP: "0.0.0.0", InternalPort: 3000},
				{ExternalIP: "0.0.0.0", InternalPort: 9222},
			},
		},
		{
			name:      "a route for a port before a route for every port",
			routes:    map[string]api.Route{"all": everyPort, "web": web},
			ports:     []uint16{3000, 9222},
			wantNames: []string{"web", "all"},
			want:      []api.FromHost{*web.FromHost, {InternalPort: 9222}},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			names, got := inboundRoutes(api.NamespaceSpec{Routes: test.routes}, test.ports)

			if !slices.Equal(names, test.wantNames) {
				t.Errorf("names = %q, want %q", names, test.wantNames)
			}

			if !slices.EqualFunc(got, test.want, sameFromHost) {
				t.Errorf("routes = %+v, want %+v", got, test.want)
			}
		})
	}
}

// sameFromHost reports whether `a` and `b` are the same route from the host, forwarded ports
// aside.
func sameFromHost(a, b api.FromHost) bool {
	return a.ExternalIP == b.ExternalIP && a.ExternalPort == b.ExternalPort &&
		a.InternalPort == b.InternalPort
}

// TestRunningRoutes checks the routes each route runs: a route for one port runs one on its host
// port; a route for every port runs one per forwarded port, sorted, or none; and the other kinds
// run one each, realized.
func TestRunningRoutes(t *testing.T) {
	docker := api.ToDocker{
		DockerHost:   "unix:///var/run/docker.sock",
		ExternalIP:   "127.0.0.2",
		InternalPort: 2375,
	}

	tests := []struct {
		name      string
		routes    map[string]api.Route
		names     []string
		listening []api.FromHost
		want      map[string][]string
	}{
		{
			name: "a route for a port and a route for every port",
			routes: map[string]api.Route{
				"all": {FromHost: &api.FromHost{}},
				"web": {FromHost: &api.FromHost{InternalPort: 3000}},
			},
			names: []string{"web", "all", "all"},
			listening: []api.FromHost{
				{ExternalIP: "127.0.0.1", ExternalPort: 41000, InternalPort: 3000},
				{ExternalIP: "127.0.0.1", ExternalPort: 41002, InternalPort: 9222},
				{ExternalIP: "127.0.0.1", ExternalPort: 41001, InternalPort: 5432},
			},
			want: map[string][]string{
				"all": {
					"from-host --external-ip 127.0.0.1 --external-port 41001 --internal-port 5432",
					"from-host --external-ip 127.0.0.1 --external-port 41002 --internal-port 9222",
				},
				"web": {
					"from-host --external-ip 127.0.0.1 --external-port 41000 --internal-port 3000",
				},
			},
		},
		{
			name:   "a route for every port with nothing listening",
			routes: map[string]api.Route{"all": {FromHost: &api.FromHost{ExternalIP: "0.0.0.0"}}},
			want:   map[string][]string{"all": {}},
		},
		{
			name: "the other kinds",
			routes: map[string]api.Route{
				"db":     {ToHost: &api.ToHost{InternalPort: 5432}},
				"docker": {ToDocker: &api.ToDocker{}},
				"web": {ToInternet: &api.ToInternet{
					AllowedCIDRs: []string{"0.0.0.0/0", "::/0"},
				}},
			},
			want: map[string][]string{
				"db": {"to-host --internal-port 5432 --external-port 5432"},
				"docker": {
					"to-docker --docker-host unix:///var/run/docker.sock " +
						"--external-ip 127.0.0.2 --internal-port 2375",
				},
				"web": {"to-internet --allowed-cidr 0.0.0.0/0 --allowed-cidr ::/0"},
			},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			spec := api.NamespaceSpec{Routes: test.routes}

			running := runningRoutes(spec, test.names, test.listening, docker)

			got := map[string][]string{}
			for name, routes := range running {
				got[name] = []string{}
				for _, route := range routes {
					got[name] = append(got[name], route.String())
				}
			}

			if !maps.EqualFunc(got, test.want, slices.Equal) {
				t.Errorf("running routes = %q, want %q", got, test.want)
			}
		})
	}
}

// TestForwardEveryPort checks that a route for every port forwards a port that starts listening
// inside from a host port get's status.routes shows, and closes that host port once the port
// stops listening, without get asking.
func TestForwardEveryPort(t *testing.T) {
	spec := api.NamespaceSpec{Routes: map[string]api.Route{"all": {FromHost: &api.FromHost{}}}}

	d, err := Start(paths.RootDir(t.TempDir()), "forward", spec)
	if err != nil {
		t.Skipf("can't start a namespace here: %v", err)
	}
	defer d.Close()

	listener, err := d.ns.Listen("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}

	go answer(listener, "inside")

	internal := uint16(listener.Addr().(*net.TCPAddr).Port)

	running := d.Get().Status.Routes["all"]
	if len(running) != 1 || running[0].FromHost.InternalPort != internal {
		t.Fatalf("status.routes.all = %q, want port %d", running, internal)
	}

	address := net.JoinHostPort("127.0.0.1", strconv.Itoa(int(running[0].FromHost.ExternalPort)))
	if got := read(address); got != "inside" {
		t.Errorf("host port %s answered %q, want %q", address, got, "inside")
	}

	_ = listener.Close()

	closed := func() bool {
		conn, err := net.Dial("tcp", address)
		if err == nil {
			_ = conn.Close()
		}

		return err != nil
	}

	if !eventually(closed, 3*forwardInterval) {
		t.Errorf("host port %s still listens after the port inside stopped", address)
	}

	if running, ok := d.Get().Status.Routes["all"]; !ok || len(running) != 0 {
		t.Errorf("status.routes.all = %q after the port stopped, want an empty list", running)
	}
}

// TestForwardsWriteFailure checks that a change whose forwards file can't be written fails and
// closes the host ports it opened, so no other namespace's route to the host reaches a port the
// file doesn't list, and that the change goes through once the file can be written: for a route
// for a port when it's added again, and for a route for every port on the next look.
func TestForwardsWriteFailure(t *testing.T) {
	external := uint16(freeHostPort(t))
	all := api.NamespaceSpec{Routes: map[string]api.Route{"all": {FromHost: &api.FromHost{}}}}
	web := api.NamespaceSpec{Routes: map[string]api.Route{
		"web": {FromHost: &api.FromHost{ExternalPort: external, InternalPort: 80}},
	}}

	tests := []struct {
		name string

		// spec is the namespace's spec when it starts.
		spec api.NamespaceSpec

		// fail makes the change that fails, and returns the port inside it forwards.
		fail func(t *testing.T, d *Daemon) uint16

		// retry makes the change again, or is nil if the namespace tries again by itself.
		retry func(d *Daemon) error
	}{
		{
			name: "a route for a port",
			fail: func(t *testing.T, d *Daemon) uint16 {
				t.Helper()

				if err := d.AddRoutes(web); err == nil {
					t.Error("AddRoutes succeeded without writing the forwards file")
				}

				if got := read(fmt.Sprintf("127.0.0.1:%d", external)); got != "" {
					t.Errorf("host port %d answered %q after the change failed", external, got)
				}

				return 80
			},
			retry: func(d *Daemon) error { return d.AddRoutes(web) },
		},
		{
			name: "a route for every port",
			spec: all,
			fail: func(t *testing.T, d *Daemon) uint16 {
				t.Helper()

				listener, err := d.ns.Listen("127.0.0.1:0")
				if err != nil {
					t.Fatal(err)
				}

				t.Cleanup(func() { _ = listener.Close() })

				if running := d.Get().Status.Routes["all"]; len(running) != 0 {
					t.Errorf("status.routes.all = %q after the change failed, want none", running)
				}

				return uint16(listener.Addr().(*net.TCPAddr).Port)
			},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			root := paths.RootDir(t.TempDir())

			d, err := Start(root, "unwritable", test.spec)
			if err != nil {
				t.Skipf("can't start a namespace here: %v", err)
			}
			defer d.Close()

			path := root.Namespace("unwritable").ForwardsFile()
			blockFile(t, path)

			internal := test.fail(t, d)

			if err := os.RemoveAll(path); err != nil {
				t.Fatal(err)
			}

			if test.retry != nil {
				if err := test.retry(d); err != nil {
					t.Fatalf("the change failed again once the file could be written: %v", err)
				}
			}

			written := func() bool {
				forwards, err := readForwards(path)
				return err == nil && len(forwards) == 1 && forwards[0].InternalPort == internal
			}

			if !eventually(written, 3*forwardInterval) {
				t.Errorf("the forwards file never listed port %d", internal)
			}
		})
	}
}

// TestFailedRestoreClosesHostPorts checks that when a change of the routes from the host fails and
// going back fails too, no host port into the namespace listens that its forwards file doesn't
// list, so no other namespace's route to the host reaches it; and that once the file can be
// written, and the old host port is free, the namespace opens its routes' host ports again by
// itself, even with the same ports listening inside.
func TestFailedRestoreClosesHostPorts(t *testing.T) {
	before, after := distinctHostPorts(t)
	all := api.Route{FromHost: &api.FromHost{}}

	tests := []struct {
		name string

		// routes are the namespace's routes from the host, given the port listening inside.
		routes func(inside uint16) map[string]api.Route

		// change are the routes the change that fails makes, given the port listening inside.
		change func(inside uint16) map[string]api.Route

		// takeOld is whether the host takes `before` when the write fails, so going back can't
		// listen on it again.
		takeOld bool
	}{
		{
			name:    "a moved port, the old one taken",
			routes:  func(inside uint16) map[string]api.Route { return webOn(before, inside) },
			change:  func(inside uint16) map[string]api.Route { return webOn(after, inside) },
			takeOld: true,
		},
		{
			name:   "a moved port, every write failing",
			routes: func(inside uint16) map[string]api.Route { return webOn(before, inside) },
			change: func(inside uint16) map[string]api.Route { return webOn(after, inside) },
		},
		{
			name:   "a route for every port, every write failing",
			routes: func(uint16) map[string]api.Route { return map[string]api.Route{"all": all} },
			change: func(inside uint16) map[string]api.Route {
				routes := webOn(after, inside)
				routes["all"] = all

				return routes
			},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			root := paths.RootDir(t.TempDir())

			d, err := Start(root, "restore", api.NamespaceSpec{})
			if err != nil {
				t.Skipf("can't start a namespace here: %v", err)
			}
			defer d.Close()

			inside := answerInside(t, d)

			spec := api.NamespaceSpec{Routes: test.routes(inside)}
			if err := d.replace(spec); err != nil {
				t.Fatal(err)
			}

			ports := append(hostPortsOf(d), after)

			stop := failWrites(t, d, before, test.takeOld)

			if err := d.replace(api.NamespaceSpec{Routes: test.change(inside)}); err == nil {
				t.Fatal("the change succeeded without writing the forwards file")
			}

			checkListed(t, root.Namespace("restore").ForwardsFile(), ports)

			stop()

			reopened := func() bool {
				open := hostPortsOf(d)
				closed := func(p uint16) bool {
					return read(fmt.Sprintf("127.0.0.1:%d", p)) != "inside"
				}

				return len(open) == len(spec.Routes) && !slices.ContainsFunc(open, closed)
			}

			if !eventually(reopened, 5*forwardInterval) {
				t.Errorf("host ports %v after the writes worked again, want %d reaching inside",
					hostPortsOf(d), len(spec.Routes))
			}
		})
	}
}

// distinctHostPorts are two different TCP ports on the host's 127.0.0.1 that nothing listens on.
func distinctHostPorts(t *testing.T) (uint16, uint16) {
	t.Helper()

	first := uint16(freeHostPort(t))

	for {
		if second := uint16(freeHostPort(t)); second != first {
			return first, second
		}
	}
}

// answerInside answers every connection to a free port inside `d` with "inside", and returns the
// port.
func answerInside(t *testing.T, d *Daemon) uint16 {
	t.Helper()

	listener, err := d.ns.Listen("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}

	go answer(listener, "inside")

	return uint16(listener.Addr().(*net.TCPAddr).Port)
}

// hostPortsOf are the host ports status.routes shows `d`'s routes from the host listening on.
func hostPortsOf(d *Daemon) []uint16 {
	var ports []uint16

	for _, routes := range d.Get().Status.Routes {
		for _, route := range routes {
			if route.FromHost != nil {
				ports = append(ports, route.FromHost.ExternalPort)
			}
		}
	}

	return ports
}

// checkListed fails the test if one of the host's `ports` reaches inside but the forwards file at
// `path` doesn't list it.
func checkListed(t *testing.T, path string, ports []uint16) {
	t.Helper()

	forwards, err := readForwards(path)
	if err != nil {
		t.Fatal(err)
	}

	for _, port := range ports {
		listed := slices.ContainsFunc(forwards, func(f api.FromHost) bool {
			return f.ExternalPort == port
		})

		if got := read(fmt.Sprintf("127.0.0.1:%d", port)); got == "inside" && !listed {
			t.Errorf("host port %d reaches inside, but the forwards file lists %v", port, forwards)
		}
	}
}

// webOn are routes with one from the host's `port` to `inside`.
func webOn(port, inside uint16) map[string]api.Route {
	return map[string]api.Route{
		"web": {FromHost: &api.FromHost{ExternalPort: port, InternalPort: inside}},
	}
}

// failWrites makes every forwards file write fail until the function it returns is called,
// swapping writeFile while it holds `d`'s lock, under which `d` writes. With `take`, the first
// failure also listens on the host's `port`, as another program could, until then too; it fails
// the test if it can't.
func failWrites(t *testing.T, d *Daemon, port uint16, take bool) func() {
	t.Helper()

	d.mu.Lock()
	defer d.mu.Unlock()

	original := writeFile

	var (
		once  sync.Once
		taken net.Listener
	)

	writeFile = func(string, []byte, os.FileMode) error {
		if take {
			once.Do(func() {
				var err error
				if taken, err = net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port)); err != nil {
					t.Errorf("take the host's port %d: %v", port, err)
				}
			})
		}

		return errors.New("no space left on device")
	}

	stop := func() {
		d.mu.Lock()
		defer d.mu.Unlock()

		writeFile = original

		if taken != nil {
			_ = taken.Close()
		}
	}

	t.Cleanup(stop)

	return stop
}

// blockFile puts a folder that isn't empty at `path`, so no file can be written there.
func blockFile(t *testing.T, path string) {
	t.Helper()

	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}

	if err := os.MkdirAll(filepath.Join(path, "blocker"), 0o700); err != nil {
		t.Fatal(err)
	}
}

// freeHostPort is a TCP port on the host's 127.0.0.1 that nothing listens on.
func freeHostPort(t *testing.T) int {
	t.Helper()

	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()

	return l.Addr().(*net.TCPAddr).Port
}

// TestAddRouteOnForwardedPort checks that adding a route on a forwarded port's host port is
// refused, naming the route that holds it, unless the new route has that route's name.
func TestAddRouteOnForwardedPort(t *testing.T) {
	tests := []struct {
		name    string
		route   string
		wantErr string
	}{
		{name: "another name", route: "web", wantErr: "is taken by route all"},
		{name: "the same name", route: "all"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			everyPort := api.Route{FromHost: &api.FromHost{}}
			spec := api.NamespaceSpec{Routes: map[string]api.Route{"all": everyPort}}

			d, err := Start(paths.RootDir(t.TempDir()), "taken", spec)
			if err != nil {
				t.Skipf("can't start a namespace here: %v", err)
			}
			defer d.Close()

			listener, err := d.ns.Listen("127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			defer listener.Close()

			running := d.Get().Status.Routes["all"]
			if len(running) != 1 {
				t.Fatalf("status.routes.all = %q, want one forwarded port", running)
			}

			taken := api.Route{FromHost: &api.FromHost{
				ExternalPort: running[0].FromHost.ExternalPort,
				InternalPort: 80,
			}}

			err = d.AddRoutes(api.NamespaceSpec{Routes: map[string]api.Route{test.route: taken}})
			if got := fmt.Sprint(err); (err == nil) != (test.wantErr == "") ||
				!strings.Contains(got, test.wantErr) {
				t.Errorf("AddRoutes = %v, want an error with %q", err, test.wantErr)
			}
		})
	}
}

// answer writes `reply` to each connection `listener` accepts, and closes it, until it closes.
func answer(listener net.Listener, reply string) {
	for {
		conn, err := listener.Accept()
		if err != nil {
			return
		}

		_, _ = conn.Write([]byte(reply))
		_ = conn.Close()
	}
}

// read is what the TCP `address` sends before it closes, or "" if it can't be reached.
func read(address string) string {
	conn, err := net.DialTimeout("tcp", address, time.Second)
	if err != nil {
		return ""
	}
	defer conn.Close()

	_ = conn.SetDeadline(time.Now().Add(time.Second))

	data, _ := io.ReadAll(conn)

	return string(data)
}

// eventually reports whether `done` returns true within `timeout`.
func eventually(done func() bool, timeout time.Duration) bool {
	for deadline := time.Now().Add(timeout); time.Now().Before(deadline); {
		if done() {
			return true
		}

		time.Sleep(50 * time.Millisecond)
	}

	return false
}

// TestLogRefusedForgets checks that logRefused remembers each destination it logged, and forgets
// those last refused over a minute ago.
func TestLogRefusedForgets(t *testing.T) {
	old := netip.MustParseAddrPort("10.0.0.1:80")
	recent := netip.MustParseAddrPort("10.0.0.2:80")
	next := netip.MustParseAddrPort("10.0.0.3:80")

	d := &Daemon{refused: map[netip.AddrPort]time.Time{
		old:    time.Now().Add(-2 * time.Minute),
		recent: time.Now(),
	}}

	d.logRefused(next, errors.New("refused"))

	got := slices.SortedFunc(maps.Keys(d.refused), netip.AddrPort.Compare)
	if want := []netip.AddrPort{recent, next}; !slices.Equal(got, want) {
		t.Errorf("remembers %v, want %v", got, want)
	}
}

// TestAnswer checks that answer refuses a query on port 53 for a name a route to the internet
// blocks, with NXDOMAIN, and leaves every other datagram to go on.
func TestAnswer(t *testing.T) {
	blocking := []api.Route{{ToInternet: &api.ToInternet{BlockedDomains: []string{"example.com"}}}}

	tests := []struct {
		name        string
		routes      []api.Route
		destination string
		query       string
		nxdomain    bool
	}{
		{
			name:        "a blocked name",
			routes:      blocking,
			destination: "1.1.1.1:53",
			query:       "api.example.com.",
			nxdomain:    true,
		},
		{
			name:        "an allowed name",
			routes:      blocking,
			destination: "1.1.1.1:53",
			query:       "example.org.",
		},
		{
			name:        "another port",
			routes:      blocking,
			destination: "1.1.1.1:5353",
			query:       "api.example.com.",
		},
		{
			name:        "nothing blocked",
			destination: "1.1.1.1:53",
			query:       "api.example.com.",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			d := &Daemon{}
			d.policy.Store(&firewall.Policy{Routes: test.routes})

			reply := d.answer(netip.MustParseAddrPort(test.destination), query(t, test.query))
			if !test.nxdomain {
				if reply != nil {
					t.Errorf("answer = %x, want none", reply)
				}

				return
			}

			var message dnsmessage.Message
			if err := message.Unpack(reply); err != nil {
				t.Fatalf("answer = %x: %v", reply, err)
			}

			if message.RCode != dnsmessage.RCodeNameError {
				t.Errorf("answer's rcode = %v, want NXDOMAIN", message.RCode)
			}
		})
	}
}

// query is a DNS query for the A records of `name`.
func query(t *testing.T, name string) []byte {
	t.Helper()

	message := dnsmessage.Message{
		ID:               7,
		RecursionDesired: true,
		Questions: []dnsmessage.Question{{
			Name:  dnsmessage.MustNewName(name),
			Type:  dnsmessage.TypeA,
			Class: dnsmessage.ClassINET,
		}},
	}

	packed, err := message.Pack()
	if err != nil {
		t.Fatal(err)
	}

	return packed
}

// TestSameDocker checks which routes to Docker sameDocker counts as the one running.
func TestSameDocker(t *testing.T) {
	running := api.ToDocker{
		InternalPort: 2375,
		DockerHost:   "unix:///d.sock",
		ExternalIP:   "127.0.0.2",
	}

	tests := []struct {
		name  string
		route api.ToDocker
		want  bool
	}{
		{name: "the same", route: running, want: true},
		{
			name:  "no external IP",
			route: api.ToDocker{InternalPort: 2375, DockerHost: "unix:///d.sock"},
			want:  true,
		},
		{
			name: "another external IP",
			route: api.ToDocker{
				InternalPort: 2375,
				DockerHost:   "unix:///d.sock",
				ExternalIP:   "127.0.0.3",
			},
			want: false,
		},
		{
			name:  "another internal port",
			route: api.ToDocker{InternalPort: 2376, DockerHost: "unix:///d.sock"},
			want:  false,
		},
		{
			name:  "another Docker host",
			route: api.ToDocker{InternalPort: 2375, DockerHost: "unix:///e.sock"},
			want:  false,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := sameDocker(test.route, running); got != test.want {
				t.Errorf("sameDocker = %v, want %v", got, test.want)
			}
		})
	}
}

// TestLockExternalIP checks which external IP a route to Docker gets, and that one another
// namespace holds is refused.
func TestLockExternalIP(t *testing.T) {
	tests := []struct {
		name string

		// others are the IPs other namespaces hold.
		others []string

		// held is the IP the namespace holds already, if any.
		held string

		// route is the route's external IP.
		route string

		// want is the IP the route gets, or "" if it's refused.
		want string
	}{
		{name: "the first free one", want: "127.0.0.2"},
		{name: "skipping a taken one", others: []string{"127.0.0.2"}, want: "127.0.0.3"},
		{name: "keeping its own", held: "127.0.0.5", want: "127.0.0.5"},
		{name: "naming its own", held: "127.0.0.5", route: "127.0.0.5", want: "127.0.0.5"},
		{name: "naming a free one", held: "127.0.0.5", route: "127.0.0.6", want: "127.0.0.6"},
		{name: "naming another namespace's", others: []string{"127.0.0.7"}, route: "127.0.0.7"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			root := paths.RootDir(t.TempDir())

			for _, ip := range test.others {
				other := &Daemon{root: root}

				held, err := other.tryLockIP(netip.MustParseAddr(ip))
				if err != nil {
					t.Fatal(err)
				}

				t.Cleanup(func() { other.setIPLock(nil) })
				other.setIPLock(held)
			}

			d := &Daemon{root: root}

			t.Cleanup(func() { d.setIPLock(nil) })

			if test.held != "" {
				held, err := d.tryLockIP(netip.MustParseAddr(test.held))
				if err != nil {
					t.Fatal(err)
				}

				d.setIPLock(held)
			}

			held, err := d.lockExternalIP(&api.ToDocker{ExternalIP: test.route})
			if test.want == "" {
				if err == nil {
					t.Errorf("lockExternalIP = %s, want an error", held.ip)
				}

				return
			}

			if err != nil {
				t.Fatal(err)
			}

			if held != d.heldIP {
				defer held.lock.Close()
			}

			if got := held.ip.String(); got != test.want {
				t.Errorf("lockExternalIP = %s, want %s", got, test.want)
			}
		})
	}
}

// TestDockerRollback checks that a change to the route to Docker that fails, here because its
// internal port is taken inside, goes back to the route as it was, with the IP it held.
func TestDockerRollback(t *testing.T) {
	route := api.Route{ToDocker: &api.ToDocker{InternalPort: 2375, DockerHost: "unix:///none.sock"}}

	spec := api.NamespaceSpec{Routes: map[string]api.Route{"docker": route}}

	d, err := Start(paths.RootDir(t.TempDir()), "rollback", spec)
	if err != nil {
		t.Skipf("can't start a namespace here: %v", err)
	}
	defer d.Close()

	taken, err := d.ns.Listen("127.0.0.1:2376")
	if err != nil {
		t.Fatal(err)
	}
	defer taken.Close()

	moved := api.Route{ToDocker: &api.ToDocker{InternalPort: 2376, DockerHost: "unix:///none.sock"}}

	err = d.replace(api.NamespaceSpec{Routes: map[string]api.Route{"docker": moved}})
	if err == nil {
		t.Fatal("Replace onto a taken port succeeded")
	}

	got := d.Get().Status.Routes["docker"]
	if len(got) != 1 || got[0].ToDocker == nil {
		t.Fatalf("status.routes.docker after the rollback = %q, want the route to Docker", got)
	}

	if docker := *got[0].ToDocker; docker.InternalPort != 2375 || docker.ExternalIP == "" {
		t.Errorf("route to Docker after the rollback = %+v, want port 2375 and its IP", docker)
	}
}

// TestRemoveDocker checks that removing the route to Docker, or moving it to another Docker daemon
// or external IP, removes the namespace's containers, volumes and networks from the daemon it
// used, and that a change that keeps both removes nothing.
func TestRemoveDocker(t *testing.T) {
	tests := []struct {
		name string

		// change changes the routes of a namespace whose route to Docker reaches `dockerHost`.
		change func(d *Daemon, dockerHost string) error

		// removes is whether the namespace's objects are removed.
		removes bool
	}{
		{
			name: "removing the route",
			change: func(d *Daemon, _ string) error {
				return d.RemoveRoutes([]string{"docker"})
			},
			removes: true,
		},
		{
			name: "another docker_host",
			change: func(d *Daemon, dockerHost string) error {
				return d.replace(api.NamespaceSpec{Routes: map[string]api.Route{
					"docker": {ToDocker: &api.ToDocker{DockerHost: dockerHost + "-other"}},
				}})
			},
			removes: true,
		},
		{
			name: "another external_ip",
			change: func(d *Daemon, dockerHost string) error {
				return d.replace(api.NamespaceSpec{Routes: map[string]api.Route{
					"docker": {ToDocker: &api.ToDocker{
						ExternalIP: "127.0.0.9",
						DockerHost: dockerHost,
					}},
				}})
			},
			removes: true,
		},
		{
			name: "another internal_port",
			change: func(d *Daemon, dockerHost string) error {
				return d.replace(api.NamespaceSpec{Routes: map[string]api.Route{
					"docker": {ToDocker: &api.ToDocker{InternalPort: 2376, DockerHost: dockerHost}},
				}})
			},
			removes: false,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			docker := startRemoveDocker(t)
			route := api.Route{ToDocker: &api.ToDocker{DockerHost: docker.host}}

			spec := api.NamespaceSpec{Routes: map[string]api.Route{"docker": route}}

			d, err := Start(paths.RootDir(t.TempDir()), "removes", spec)
			if err != nil {
				t.Skipf("can't start a namespace here: %v", err)
			}
			defer d.Close()

			if err := test.change(d, docker.host); err != nil {
				t.Fatal(err)
			}

			want := []string(nil)
			if test.removes {
				want = []string{"/containers/c1", "/volumes/v1", "/networks/n1"}
			}

			if got := docker.removed(); !slices.Equal(got, want) {
				t.Errorf("removed %q, want %q", got, want)
			}
		})
	}
}

// TestMoveExternalIP checks that moving the route to Docker to another external IP on the same
// Docker daemon removes the objects the namespace had on the old IP once the change has succeeded,
// but not objects created after the move, and that a move that fails removes nothing.
func TestMoveExternalIP(t *testing.T) {
	tests := []struct {
		name string

		// takenPort is a port taken inside, which the move fails to listen on.
		takenPort uint16

		wantErr bool
		want    []string
	}{
		{
			name: "objects created after the move stay",
			want: []string{"/containers/c1", "/volumes/v1", "/networks/n1"},
		},
		{name: "a failed move", takenPort: 2376, wantErr: true},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			docker := startRemoveDocker(t)
			route := api.Route{ToDocker: &api.ToDocker{DockerHost: docker.host}}

			d, err := Start(paths.RootDir(t.TempDir()), "moved", api.NamespaceSpec{
				Routes: map[string]api.Route{"docker": route},
			})
			if err != nil {
				t.Skipf("can't start a namespace here: %v", err)
			}
			defer d.Close()

			if test.takenPort != 0 {
				taken, err := d.ns.Listen(fmt.Sprintf("127.0.0.1:%d", test.takenPort))
				if err != nil {
					t.Fatal(err)
				}
				defer taken.Close()
			}

			docker.onList = func() { docker.addContainer("c2") }

			moved := api.Route{ToDocker: &api.ToDocker{
				InternalPort: 2376,
				ExternalIP:   "127.0.0.9",
				DockerHost:   docker.host,
			}}

			err = d.replace(api.NamespaceSpec{Routes: map[string]api.Route{"docker": moved}})
			if (err != nil) != test.wantErr {
				t.Errorf("replace: %v, want an error: %t", err, test.wantErr)
			}

			if got := docker.removed(); !slices.Equal(got, test.want) {
				t.Errorf("removed %q, want %q", got, test.want)
			}
		})
	}
}

// removeDocker is a fake Docker daemon with one container, volume and network, which records
// what's removed.
type removeDocker struct {
	// host is the daemon's address, as DOCKER_HOST names it.
	host string

	// mu guards deleted.
	mu sync.Mutex

	// deleted are the paths of the objects removed.
	deleted []string

	// containers are the IDs of the containers it lists.
	containers []string

	// onList, if set, is called once it has listed the containers.
	onList func()
}

// startRemoveDocker serves a fake Docker daemon on a Unix socket until the test ends.
func startRemoveDocker(t *testing.T) *removeDocker {
	t.Helper()

	socket := filepath.Join(t.TempDir(), "d.sock")

	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}

	docker := &removeDocker{host: "unix://" + socket, containers: []string{"c1"}}
	server := &http.Server{Handler: docker, ReadHeaderTimeout: time.Minute}

	go func() { _ = server.Serve(listener) }()

	t.Cleanup(func() { _ = server.Close() })

	return docker
}

func (f *removeDocker) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch {
	case r.Method == http.MethodDelete:
		f.mu.Lock()
		f.deleted = append(f.deleted, r.URL.Path)
		f.mu.Unlock()
	case r.URL.Path == "/containers/json":
		f.listContainers(w)
	case r.URL.Path == "/volumes":
		_, _ = io.WriteString(w, `{"Volumes":[{"Name":"v1"}]}`)
	case r.URL.Path == "/networks":
		_, _ = io.WriteString(w, `[{"Id":"n1"}]`)
	default:
		http.NotFound(w, r)
	}
}

// listContainers answers a list of the containers, then calls onList.
func (f *removeDocker) listContainers(w http.ResponseWriter) {
	f.mu.Lock()

	listed := make([]map[string]string, 0, len(f.containers))
	for _, id := range f.containers {
		listed = append(listed, map[string]string{"Id": id})
	}

	f.mu.Unlock()

	_ = json.NewEncoder(w).Encode(listed)

	if f.onList != nil {
		f.onList()
	}
}

// addContainer adds the container `id` to those it lists.
func (f *removeDocker) addContainer(id string) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.containers = append(f.containers, id)
}

// removed is the paths of the objects removed so far.
func (f *removeDocker) removed() []string {
	f.mu.Lock()
	defer f.mu.Unlock()

	return slices.Clone(f.deleted)
}

// TestEnv checks a command's environment inside, with and without a route to Docker.
func TestEnv(t *testing.T) {
	d := &Daemon{name: "web"}

	tests := []struct {
		name       string
		env        []string
		dockerPort uint16
		want       []string
	}{
		{
			name: "no Docker",
			env:  []string{"A=1"},
			want: []string{"A=1", "NETWORK_NAMESPACE=web"},
		},
		{
			name:       "a route to Docker",
			env:        []string{"DOCKER_HOST=unix:///var/run/docker.sock"},
			dockerPort: 2375,
			want: []string{
				"NETWORK_NAMESPACE=web",
				"DOCKER_HOST=tcp://127.0.0.1:2375",
			},
		},
		{
			name: "a namespace's name already set",
			env:  []string{"NETWORK_NAMESPACE=db"},
			want: []string{"NETWORK_NAMESPACE=web"},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := d.env(test.env, test.dockerPort); !slices.Equal(got, test.want) {
				t.Errorf("env = %q, want %q", got, test.want)
			}
		})
	}
}
