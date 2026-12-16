// Package daemon runs a network namespace: it starts the namespace, carries its routes, and
// applies updates to its spec.
package daemon

import (
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"sync"
	"time"

	"github.com/gofrs/flock"
	"golang.org/x/sys/unix"

	"github.com/orianna-ai/network-namespace/internal/api"
	"github.com/orianna-ai/network-namespace/internal/loopback"
	"github.com/orianna-ai/network-namespace/internal/paths"
	"github.com/orianna-ai/network-namespace/internal/shim"
	"github.com/orianna-ai/network-namespace/internal/tcpproxy"
)

// gatewayIP is where commands inside reach the host: its own localhost.
const gatewayIP = "127.0.0.1"

// dialTimeout is how long a connection from the host to a port inside may take. A port bound but
// not yet listening doesn't refuse connections on macOS, it lets them wait.
const dialTimeout = 5 * time.Second

// Daemon serves one network namespace. On macOS a namespace is a loopback address of its own,
// which the shim moves its commands' sockets to.
type Daemon struct {
	// name names the namespace.
	name string

	// root is the folder that holds every namespace, and the locks on their addresses.
	root string

	// loopbackIP is the namespace's loopback address, where its commands listen.
	loopbackIP netip.Addr

	// ipLock reserves loopbackIP for this namespace.
	ipLock *flock.Flock

	// inbound listens on the host ports of routes from the host.
	inbound *tcpproxy.Inbound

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

	// routes are the spec's routes as they run, with the host ports inbound routes listen on.
	routes []api.Route
}

// Start starts the namespace `name` in `root` as `spec` describes.
func Start(root, name string, spec api.NamespaceSpec) (*Daemon, error) {
	spec = spec.WithDefaults()
	if err := spec.Validate(); err != nil {
		return nil, err
	}

	if _, err := shim.LibraryPath(root); err != nil {
		return nil, err
	}

	if err := makeDirs(root, name); err != nil {
		return nil, err
	}

	loopbackIP, lock, err := loopback.Reserve()
	if err != nil {
		return nil, err
	}

	d := &Daemon{
		name:       name,
		root:       root,
		loopbackIP: loopbackIP,
		ipLock:     lock,
		done:       make(chan struct{}),
	}
	d.inbound = tcpproxy.NewInbound(d)
	d.spec = api.NamespaceSpec{Subnet: spec.Subnet, MTU: spec.MTU}

	killAll(paths.PIDsDir(root, name))

	if err := d.Replace(spec); err != nil {
		d.Close()
		return nil, err
	}

	return d, nil
}

// makeDirs makes the namespace's folders, with no ports left from a namespace before it.
func makeDirs(root, name string) error {
	if err := os.RemoveAll(paths.ListeningPortsDir(root, name)); err != nil {
		return err
	}

	for _, dir := range []string{paths.PIDsDir(root, name), paths.ListeningPortsDir(root, name)} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return err
		}
	}

	return nil
}

// Get describes the namespace.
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
			IP:             d.loopbackIP.String(),
			GatewayIP:      gatewayIP,
			Dir:            paths.NamespaceDir(d.root, d.name),
			ListeningPorts: listening(paths.ListeningPortsDir(d.root, d.name), d.loopbackIP),
		},
	}
}

// apply makes the namespace's routes `spec`'s.
func (d *Daemon) apply(spec api.NamespaceSpec) error {
	if spec.ToDocker() != nil {
		return errors.New("routes to Docker aren't supported on macOS yet")
	}

	var fromHost []api.FromHost

	for _, route := range spec.Routes {
		if route.FromHost != nil {
			fromHost = append(fromHost, *route.FromHost)
		}
	}

	listening, err := d.inbound.Set(fromHost)
	if err != nil {
		return err
	}

	routes := make([]api.Route, len(spec.Routes))
	for i, route := range spec.Routes {
		if route.FromHost != nil {
			route.FromHost, listening = &listening[0], listening[1:]
		}

		routes[i] = route
	}

	if err := shim.WriteRoutes(paths.ShimRoutesFile(d.root, d.name), spec.Routes); err != nil {
		return err
	}

	d.routes = routes

	return nil
}

// Dial connects to `port` inside, if a command inside listens on it.
func (d *Daemon) Dial(port uint16) (net.Conn, error) {
	if !loopback.IsBound(d.loopbackIP, port, unix.SOCK_STREAM) {
		return nil, fmt.Errorf("nothing listens on port %d inside", port)
	}

	return net.DialTimeout("tcp", netip.AddrPortFrom(d.loopbackIP, port).String(), dialTimeout)
}

// Listen isn't supported: on macOS the namespace has no ports of its own to listen on.
func (d *Daemon) Listen(string) (net.Listener, error) {
	return nil, errors.New("listening inside isn't supported on macOS")
}

// Close ends the namespace and everything in it. It waits for a change to the routes in progress,
// and fails those that come after it with [ErrClosed].
func (d *Daemon) Close() {
	d.closeOnce.Do(func() {
		d.mu.Lock()
		d.closed = true
		d.inbound.Close()
		d.mu.Unlock()

		killAll(paths.PIDsDir(d.root, d.name))
		_ = os.Remove(paths.ShimRoutesFile(d.root, d.name))
		_ = d.ipLock.Close()

		close(d.done)
	})
}

// Done is closed when the namespace has ended.
func (d *Daemon) Done() <-chan struct{} {
	return d.done
}

// removeDocker does nothing: on macOS a namespace has no route to Docker yet.
func (d *Daemon) removeDocker(_, _ *api.ToDocker) {}
