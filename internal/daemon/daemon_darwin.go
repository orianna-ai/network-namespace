// Package daemon runs a network namespace: it starts the namespace, carries its routes, and
// applies updates to its spec. On macOS, a namespace is a loopback alias of its own, which the
// library in internal/shim moves its commands' sockets to.
package daemon

import (
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"slices"
	"sync"
	"time"

	"github.com/gofrs/flock"
	"golang.org/x/sys/unix"

	"github.com/orianna-ai/network-namespace/internal/api"
	"github.com/orianna-ai/network-namespace/internal/dockerproxy"
	"github.com/orianna-ai/network-namespace/internal/loopback"
	"github.com/orianna-ai/network-namespace/internal/paths"
	"github.com/orianna-ai/network-namespace/internal/shim"
	"github.com/orianna-ai/network-namespace/internal/tcpproxy"
)

// gatewayIP is where commands inside reach the host on macOS: the host's own localhost.
var gatewayIP = netip.AddrFrom4([4]byte{127, 0, 0, 1})

// dialTimeout is how long a connection from the host to a port inside may take. macOS lets a
// connection to a port that's bound but not listening yet wait, rather than refusing it.
const dialTimeout = 5 * time.Second

// ErrBlockedDomains is returned for a route to the internet that blocks domains, which macOS
// can't: its programs resolve names through mDNSResponder, not the namespace.
var ErrBlockedDomains = errors.New("blocked_domains isn't supported on macOS")

// Daemon serves one network namespace.
type Daemon struct {
	// name names the namespace.
	name string

	// root is the folder that holds every namespace, and the locks on their addresses.
	root paths.Root

	// ip is the namespace's loopback alias, where its commands listen.
	ip netip.Addr

	// ipLock reserves ip for this namespace.
	ipLock *flock.Flock

	// inbound listens on the host ports of routes from the host.
	inbound *tcpproxy.Inbound

	// published are the ports the namespace's containers publish on ip.
	published *publishedPorts

	// closeOnce makes Close end the namespace once.
	closeOnce sync.Once

	// done is closed when the namespace has ended.
	done chan struct{}

	// mu guards the fields below it.
	mu sync.Mutex

	// closed is whether Close has begun, after which the routes can't change.
	closed bool

	// spec is what the namespace should be.
	spec api.NamespaceSpec

	// routes are the spec's routes as they run, by name, with the host ports inbound routes listen
	// on.
	routes map[string]api.Route

	// docker serves the Docker API inside, or is nil without a route to Docker.
	docker *dockerproxy.Proxy

	// dockerRoute is the route docker serves, with its external IP, the namespace's alias.
	dockerRoute api.ToDocker
}

// Start starts the namespace `name` in `root` as `spec` describes: it builds the library its
// commands load, reserves a loopback alias, and applies the routes.
func Start(root paths.Root, name string, spec api.NamespaceSpec) (*Daemon, error) {
	spec = spec.WithDefaults()
	if err := spec.Validate(); err != nil {
		return nil, err
	}

	if _, err := shim.LibraryPath(root); err != nil {
		return nil, err
	}

	if err := makeDirs(root.Namespace(name)); err != nil {
		return nil, err
	}

	ip, lock, err := loopback.Reserve(root)
	if err != nil {
		return nil, err
	}

	d := &Daemon{
		name:      name,
		root:      root,
		ip:        ip,
		ipLock:    lock,
		published: &publishedPorts{},
		done:      make(chan struct{}),
	}
	d.inbound = tcpproxy.NewInbound(d)

	killAll(root.Namespace(name).PIDs())

	d.spec = api.NamespaceSpec{Subnet: spec.Subnet, MTU: spec.MTU}
	if err := d.replace(spec); err != nil {
		d.Close()
		return nil, err
	}

	return d, nil
}

// makeDirs makes the namespace's folders in `dir`, without the ports a namespace before it
// listened on.
func makeDirs(dir paths.NamespaceDir) error {
	if err := os.RemoveAll(dir.ListeningPorts()); err != nil {
		return err
	}

	for _, sub := range []string{dir.PIDs(), dir.ListeningPorts()} {
		if err := os.MkdirAll(sub, 0o700); err != nil {
			return err
		}
	}

	return nil
}

// Get describes the namespace: its routes as they run, with the host ports they picked filled
// in, and its status. Its PID is the daemon's, as a namespace on macOS has no process of its own.
func (d *Daemon) Get() api.Namespace {
	d.mu.Lock()
	spec := d.spec
	spec.Routes = d.routes
	d.mu.Unlock()

	return api.Namespace{
		Name:          d.name,
		NamespaceSpec: spec,
		Status: &api.NamespaceStatus{
			PID:            os.Getpid(),
			IP:             d.ip.String(),
			GatewayIP:      gatewayIP.String(),
			Dir:            string(d.root.Namespace(d.name)),
			ListeningPorts: d.listening(),
		},
	}
}

// listening lists the ports listening on localhost inside: those commands inside listen on, and
// those the namespace's containers publish.
func (d *Daemon) listening() []uint16 {
	ports := listening(d.root.Namespace(d.name).ListeningPorts(), d.ip)
	ports = append(ports, d.published.List()...)
	slices.Sort(ports)

	return slices.Compact(ports)
}

// apply makes the namespace's routes `spec`'s: it serves the Docker API inside, listens on the
// host ports of the routes from the host, and writes the rest for the library in the namespace's
// commands.
func (d *Daemon) apply(spec api.NamespaceSpec) error {
	if err := checkSupported(spec); err != nil {
		return err
	}

	if err := d.setDocker(spec.ToDocker()); err != nil {
		return err
	}

	names := spec.RouteNames()

	listening, err := d.inbound.Set(fromHost(spec, names))
	if err != nil {
		return err
	}

	routes := make(map[string]api.Route, len(names))

	for _, name := range names {
		route := spec.Routes[name]

		if route.FromHost != nil {
			route.FromHost, listening = &listening[0], listening[1:]
		}

		if route.ToDocker != nil {
			running := d.dockerRoute
			route.ToDocker = &running
		}

		routes[name] = route
	}

	if err := shim.WriteRoutes(d.root.Namespace(d.name).ShimRoutesFile(), spec.Routes); err != nil {
		return err
	}

	d.routes = routes

	return nil
}

// checkSupported refuses the routes macOS can't carry: to the internet, blocking domains.
func checkSupported(spec api.NamespaceSpec) error {
	for _, route := range spec.Routes {
		if route.ToInternet != nil && len(route.ToInternet.BlockedDomains) > 0 {
			return ErrBlockedDomains
		}
	}

	return nil
}

// fromHost are `spec`'s routes from the host, in the order of `names`.
func fromHost(spec api.NamespaceSpec, names []string) []api.FromHost {
	var result []api.FromHost

	for _, name := range names {
		if route := spec.Routes[name]; route.FromHost != nil {
			result = append(result, *route.FromHost)
		}
	}

	return result
}

// Dial connects to `port` on localhost inside: the namespace's alias, if a command inside is bound
// to that port of it. A command on the host listening on every address answers there too, so it's
// refused otherwise.
func (d *Daemon) Dial(port uint16) (net.Conn, error) {
	address := netip.AddrPortFrom(d.ip, port)
	if !loopback.IsBound(address, unix.SOCK_STREAM) {
		return nil, fmt.Errorf("nothing listens on port %d inside", port)
	}

	return net.DialTimeout("tcp", address.String(), dialTimeout)
}

// Listen isn't supported: on macOS, nothing but the namespace's commands listens inside.
func (d *Daemon) Listen(string) (net.Listener, error) {
	return nil, errors.New("listening inside isn't supported on macOS")
}

// Close ends the namespace and every command in it. It waits for a change to the routes in
// progress, and fails those that come after it with [ErrClosed].
func (d *Daemon) Close() {
	d.closeOnce.Do(func() {
		d.mu.Lock()
		d.closed = true
		d.inbound.Close()

		if d.docker != nil {
			d.docker.Close()
			d.docker.Remove()
		}

		d.mu.Unlock()

		killAll(d.root.Namespace(d.name).PIDs())
		_ = os.Remove(d.root.Namespace(d.name).ShimRoutesFile())
		_ = d.ipLock.Close()

		close(d.done)
	})
}

// Done is closed when the namespace has ended.
func (d *Daemon) Done() <-chan struct{} {
	return d.done
}
