// Package daemon runs a network namespace: it starts the namespace, carries its routes, and
// applies updates to its spec.
package daemon

import (
	"cmp"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/netip"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gofrs/flock"

	"github.com/orianna-ai/network-namespace/internal/api"
	"github.com/orianna-ai/network-namespace/internal/dockerproxy"
	"github.com/orianna-ai/network-namespace/internal/firewall"
	"github.com/orianna-ai/network-namespace/internal/netns"
	"github.com/orianna-ai/network-namespace/internal/netstack"
	"github.com/orianna-ai/network-namespace/internal/paths"
	"github.com/orianna-ai/network-namespace/internal/sockdiag"
	"github.com/orianna-ai/network-namespace/internal/tcpproxy"
)

// Daemon serves one network namespace.
type Daemon struct {
	// name names the namespace.
	name string

	// gateway is the address on the host's side of the link, which reaches the host.
	gateway netip.Addr

	// address is the namespace's address.
	address netip.Addr

	// localhost is where connections to 127.0.0.1 inside go when nothing inside listens on their
	// port.
	localhost netip.Addr

	// dns is where DNS queries to a loopback resolver go.
	dns netip.Addr

	// ns is the namespace's helper.
	ns *netns.Namespace

	// stack is the network stack that serves the namespace's TAP device.
	stack *netstack.Stack

	// inbound listens on the host ports of routes from the host.
	inbound *tcpproxy.Inbound

	// outbound forwards the ports of the namespace's containers to localhost inside. It outlives
	// each proxy, and closes when the route to Docker is removed.
	outbound *tcpproxy.Outbound

	// root is the folder that holds every namespace, and the locks on the addresses their
	// containers publish on.
	root string

	// closeOnce makes Close end the namespace once.
	closeOnce sync.Once

	// done is closed when the namespace has ended.
	done chan struct{}

	// policy decides where connections commands inside open may go.
	policy atomic.Pointer[firewall.Policy]

	// denied is when each destination was last refused, a time.Time by netip.AddrPort.
	denied sync.Map

	// mu guards the fields below it.
	mu sync.Mutex

	// closed is whether Close has begun, after which the routes can't change.
	closed bool

	// spec is what the namespace should be.
	spec api.NamespaceSpec

	// routes are the spec's routes as they run, with the host ports inbound routes listen on.
	routes []api.Route

	// docker serves the Docker API inside, or is nil without a route to Docker.
	docker *dockerproxy.Proxy

	// dockerRoute is the route docker serves.
	dockerRoute api.ToDocker

	// ipLock reserves dockerRoute's external IP for this namespace, or is nil without a route to
	// Docker.
	ipLock *flock.Flock

	// fallback is whether the localhost fallback is on.
	fallback bool
}

// Start starts the namespace `name` in `root` as `spec` describes.
func Start(root, name string, spec api.NamespaceSpec) (*Daemon, error) {
	spec = spec.WithDefaults()
	if err := spec.Validate(); err != nil {
		return nil, err
	}

	subnet := netip.MustParsePrefix(spec.Subnet).Masked()
	d := &Daemon{
		name:    name,
		root:    root,
		gateway: subnet.Addr().Next(),
		spec:    api.NamespaceSpec{},
		done:    make(chan struct{}),
	}
	d.address = d.gateway.Next()
	d.localhost = d.address.Next()
	d.dns = d.localhost.Next()
	d.policy.Store(&firewall.Policy{})

	ns, err := netns.Start(netns.Options{
		Address:   netip.PrefixFrom(d.address, subnet.Bits()),
		Gateway:   d.gateway,
		MTU:       spec.MTU,
		Fallback:  d.localhost,
		Resolvers: loopbackResolvers(firewall.Resolvers(resolvConf())),
		DNS:       d.dns,
	})
	if err != nil {
		return nil, err
	}

	d.ns = ns

	tap, err := ns.Tap()
	if err != nil {
		ns.Close()
		return nil, fmt.Errorf("take the TAP device: %w", err)
	}

	d.stack, err = netstack.Start(tap, netstack.Config{
		Gateway:   netip.PrefixFrom(d.gateway, subnet.Bits()),
		Addresses: []netip.Addr{d.localhost, d.dns},
		MTU:       uint32(spec.MTU),
		Dial:      d.dial,
	})
	if err != nil {
		ns.Close()
		return nil, fmt.Errorf("start the network stack: %w", err)
	}

	d.inbound = tcpproxy.NewInbound(ns)
	d.outbound = tcpproxy.NewOutbound(ns)

	d.spec = api.NamespaceSpec{Subnet: spec.Subnet, MTU: spec.MTU}
	if err := d.Replace(spec); err != nil {
		d.Close()
		return nil, err
	}

	go func() {
		<-ns.Done()
		d.Close()
	}()

	return d, nil
}

// Get describes the namespace.
func (d *Daemon) Get() api.Namespace {
	d.mu.Lock()
	spec, routes := d.spec, d.routes
	d.mu.Unlock()

	return api.Namespace{
		Name:          d.name,
		NamespaceSpec: spec,
		Status: &api.NamespaceStatus{
			PID:            d.ns.PID(),
			Address:        d.address.String(),
			Gateway:        d.gateway.String(),
			Routes:         routes,
			Dir:            paths.NamespaceDir(d.root, d.name),
			ListeningPorts: d.listening(),
		},
	}
}

// Replace changes the namespace's routes to `spec`'s. `spec`'s other fields must be empty or what
// they are. If the change fails partway, the namespace goes back to its spec as it was.
func (d *Daemon) Replace(spec api.NamespaceSpec) error {
	d.mu.Lock()
	defer d.mu.Unlock()

	spec, err := d.checkUpdate(spec)
	if err != nil {
		return err
	}

	return d.change(spec)
}

// Add adds `spec`'s routes to the namespace's as [api.NamespaceSpec.AddRoute] does. `spec`'s other
// fields must be empty or what they are. If the change fails partway, the namespace goes back to
// its spec as it was.
func (d *Daemon) Add(spec api.NamespaceSpec) error {
	d.mu.Lock()
	defer d.mu.Unlock()

	spec, err := d.checkUpdate(spec)
	if err != nil {
		return err
	}

	routes := spec.Routes

	spec.Routes = slices.Clone(d.spec.Routes)
	for _, route := range routes {
		d.addRoute(&spec, route)
	}

	return d.change(spec)
}

// checkUpdate checks `spec` as a change to the namespace, with mu held, and returns it with the
// namespace's subnet and MTU and the defaults filled in. It refuses it once Close has begun, if
// it's invalid, and if it changes the subnet or MTU.
func (d *Daemon) checkUpdate(spec api.NamespaceSpec) (api.NamespaceSpec, error) {
	if d.closed {
		return api.NamespaceSpec{}, ErrClosed
	}

	if err := spec.Validate(); err != nil {
		return api.NamespaceSpec{}, err
	}

	if err := d.checkImmutable(spec); err != nil {
		return api.NamespaceSpec{}, err
	}

	spec.Subnet, spec.MTU = d.spec.Subnet, d.spec.MTU

	return spec.WithDefaults(), nil
}

// ErrClosed is returned when the routes are changed once the namespace has begun to end.
var ErrClosed = errors.New("the namespace is ending")

// ErrNoRoute is returned when no route matches the one RemoveRoutes is given.
var ErrNoRoute = errors.New("no route matches")

// RemoveRoutes removes the routes that match `filter`, as [api.Route.Matches] has it. An inbound
// route whose host port was picked matches the port it picked, too.
func (d *Daemon) RemoveRoutes(filter api.Route) error {
	d.mu.Lock()
	defer d.mu.Unlock()

	if d.closed {
		return ErrClosed
	}

	spec := d.spec
	spec.Routes = []api.Route{}

	for i, route := range d.spec.Routes {
		if !route.Matches(filter) && (i >= len(d.routes) || !d.routes[i].Matches(filter)) {
			spec.Routes = append(spec.Routes, route)
		}
	}

	if len(spec.Routes) == len(d.spec.Routes) {
		return fmt.Errorf("%w %s", ErrNoRoute, filter)
	}

	return d.change(spec)
}

// change makes `spec` the namespace's spec. If that fails partway, the namespace goes back to
// its spec as it was. The caller holds d.mu.
func (d *Daemon) change(spec api.NamespaceSpec) error {
	if err := d.apply(spec); err != nil {
		if restoreErr := d.apply(d.spec); restoreErr != nil {
			slog.Error("restore the spec after a failed update", "err", restoreErr)
		}

		return err
	}

	d.spec = spec

	return nil
}

// addRoute adds `route` to `spec`, a copy of the namespace's spec, as [api.NamespaceSpec.AddRoute]
// does, except that it replaces an inbound route on the host port that route listens on, even if
// the spec left the port to be picked.
func (d *Daemon) addRoute(spec *api.NamespaceSpec, route api.Route) {
	clashes := func(running api.Route) bool { return api.Clash(running, route) }

	if i := slices.IndexFunc(d.routes, clashes); i >= 0 &&
		!spec.Routes[i].Equal(route) {
		spec.Routes[i] = route
		return
	}

	spec.AddRoute(route)
}

// apply makes the namespace's routes `spec`'s. The firewall and the status change only once
// everything else has.
func (d *Daemon) apply(spec api.NamespaceSpec) error {
	if err := d.setDocker(spec.Docker()); err != nil {
		return err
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

	if host := spec.HasRoute(api.KindToHost); host != d.fallback {
		if err := d.ns.SetFallback(host); err != nil {
			return fmt.Errorf("turn the localhost fallback %s: %w", onOff(host), err)
		}

		d.fallback = host
	}

	d.policy.Store(&firewall.Policy{
		Routes:    spec.Routes,
		Gateway:   d.gateway,
		Localhost: d.localhost,
		DNS:       d.dns,
		Resolvers: firewall.Resolvers(resolvConf()),
		IsHost:    firewall.IsHost,
	})

	d.routes = routes

	return nil
}

// setDocker serves the Docker API inside as `route` says, or stops serving it if `route` is nil. A
// proxy that stays the same keeps serving. A proxy that replaces another keeps its forwards, so the
// ports of running containers stay forwarded across a change, or a failed update's rollback. A
// route's external IP is locked while the namespace uses it, so another namespace can't.
func (d *Daemon) setDocker(route *api.ToDocker) error {
	if route != nil && d.docker != nil && *route == d.dockerRoute {
		return nil
	}

	lock, err := d.lockExternalIP(route)
	if err != nil {
		return err
	}

	if d.docker != nil {
		d.docker.Close()
		d.docker, d.dockerRoute = nil, api.ToDocker{}
	}

	if route == nil {
		d.outbound.Close()
		d.setIPLock(nil)

		return nil
	}

	listener, err := d.ns.Listen(fmt.Sprintf("127.0.0.1:%d", route.InternalPort))
	if err != nil {
		if lock != d.ipLock {
			_ = lock.Close()
		}

		return fmt.Errorf("listen for Docker inside: %w", err)
	}

	d.setIPLock(lock)

	d.docker = &dockerproxy.Proxy{
		Name:     d.name,
		Address:  netip.MustParseAddr(route.ExternalIP),
		Upstream: route.ExternalAddress,
		Outbound: d.outbound,
	}
	d.docker.Start(listener)
	d.dockerRoute = *route

	return nil
}

// lockExternalIP reserves `route`'s external IP for this namespace, unless it holds it already,
// and returns the lock to hold while `route` is the route to Docker, or nil without one. Docker,
// not the daemon, binds the ports containers publish on the external IP, so two namespaces sharing
// one would never see a bind fail.
func (d *Daemon) lockExternalIP(route *api.ToDocker) (*flock.Flock, error) {
	if route == nil {
		return nil, nil
	}

	path := paths.IPLock(d.root, route.ExternalIP)
	if d.ipLock != nil && d.ipLock.Path() == path {
		return d.ipLock, nil
	}

	if err := os.MkdirAll(paths.IPDir(d.root, route.ExternalIP), 0o700); err != nil {
		return nil, err
	}

	lock := flock.New(path)

	locked, err := lock.TryLock()
	if err != nil || !locked {
		_ = lock.Close()
	}

	if err != nil {
		return nil, fmt.Errorf("lock %s: %w", route.ExternalIP, err)
	}

	if !locked {
		return nil, fmt.Errorf(
			"docker external_ip %s is another namespace's: give each namespace its own",
			route.ExternalIP,
		)
	}

	return lock, nil
}

// setIPLock holds `lock`, which may be nil, and releases the lock it held before if that's another.
func (d *Daemon) setIPLock(lock *flock.Flock) {
	if d.ipLock != nil && d.ipLock != lock {
		_ = d.ipLock.Close()
	}

	d.ipLock = lock
}

// checkImmutable reports a change to a field that can't change while the namespace runs.
func (d *Daemon) checkImmutable(spec api.NamespaceSpec) error {
	var changed []string

	if spec.Subnet != "" && spec.Subnet != d.spec.Subnet {
		changed = append(changed, "subnet")
	}

	if spec.MTU != 0 && spec.MTU != d.spec.MTU {
		changed = append(changed, "mtu")
	}

	if len(changed) > 0 {
		return fmt.Errorf(
			"can't change %s of a running namespace: delete it first",
			strings.Join(changed, ", "),
		)
	}

	return nil
}

// Exec starts `command` inside, with `env` naming the namespace, in `dir`, on `stdio`.
func (d *Daemon) Exec(
	command, env []string,
	dir string,
	stdio [3]*os.File,
) (*netns.Process, error) {
	d.mu.Lock()
	dockerPort := d.dockerRoute.InternalPort
	d.mu.Unlock()

	return d.ns.Exec(command, d.env(env, dockerPort), dir, stdio)
}

// env is a command's environment inside: `env`, naming the namespace, with DOCKER_HOST served
// inside on `dockerPort` with a route to Docker, or moved from the host's loopback to the gateway
// without, on Docker's port 2375 if it names none. With a route to Docker, COMPOSE_PROJECT_NAME is
// the namespace's, unless `env` sets it.
func (d *Daemon) env(env []string, dockerPort uint16) []string {
	env = setEnv(env, "NETWORK_NAMESPACE", d.name)

	if dockerPort != 0 {
		if !slices.ContainsFunc(env, isComposeProjectName) {
			env = setEnv(env, "COMPOSE_PROJECT_NAME", composeProjectName(d.name))
		}

		return setEnv(env, "DOCKER_HOST", fmt.Sprintf("tcp://127.0.0.1:%d", dockerPort))
	}

	for _, kv := range env {
		dockerHost, ok := strings.CutPrefix(kv, "DOCKER_HOST=")
		if !ok {
			continue
		}

		if u, err := url.Parse(dockerHost); err == nil && u.Scheme == "tcp" {
			if ip, err := netip.ParseAddr(u.Hostname()); (err == nil && ip.IsLoopback()) ||
				u.Hostname() == "localhost" {
				port := cmp.Or(u.Port(), strconv.Itoa(api.DefaultDockerInternalPort))
				u.Host = net.JoinHostPort(d.gateway.String(), port)
				env = setEnv(env, "DOCKER_HOST", u.String())
			}
		}
	}

	return env
}

// isComposeProjectName reports whether `kv` sets COMPOSE_PROJECT_NAME.
func isComposeProjectName(kv string) bool {
	return strings.HasPrefix(kv, "COMPOSE_PROJECT_NAME=")
}

// composeProjectName is the Compose project name of the namespace `name`: its name in lower case,
// with dots as dashes, as Compose allows only lower case letters, digits, dashes and underscores.
// Compose names a project after its directory otherwise, so two namespaces of one repository
// would share their containers.
func composeProjectName(name string) string {
	return strings.ReplaceAll(strings.ToLower(name), ".", "-")
}

// setEnv is `env` with `key` set to `value`, in place of any value it had.
func setEnv(env []string, key, value string) []string {
	result := slices.DeleteFunc(
		slices.Clone(env),
		func(kv string) bool { return strings.HasPrefix(kv, key+"=") },
	)

	return append(result, key+"="+value)
}

// Close ends the namespace and everything in it. It waits for a change to the routes in progress,
// and fails those that come after it with [ErrClosed], so none reopens a port or retakes a lock.
func (d *Daemon) Close() {
	d.closeOnce.Do(func() {
		d.mu.Lock()
		d.closed = true

		if d.inbound != nil {
			d.inbound.Close()
		}

		if d.docker != nil {
			d.docker.Close()
		}

		if d.outbound != nil {
			d.outbound.Close()
		}

		d.setIPLock(nil)
		d.mu.Unlock()

		d.ns.Close()

		if d.stack != nil {
			d.stack.Close()
		}

		close(d.done)
	})
}

// Done is closed when the namespace has ended.
func (d *Daemon) Done() <-chan struct{} {
	return d.done
}

// dial opens a connection a command inside opened out of the namespace, as the firewall allows.
// A TCP connection to the localhost fallback comes here when the helper hadn't seen anything
// listen on its port inside; if something has started to since, the connection goes to it.
func (d *Daemon) dial(network string, destination netip.AddrPort) (net.Conn, error) {
	policy := d.policy.Load()

	target, err := policy.Target(destination)
	if err != nil {
		d.logRefused(destination, err)
		return nil, err
	}

	if network == "tcp" && destination.Addr() == d.localhost &&
		d.listeningInside(destination.Port()) {
		return d.ns.Dial(destination.Port())
	}

	return net.DialTimeout(network, target.String(), 10*time.Second)
}

// logRefused logs a refused connection, once a minute for each destination. It forgets
// destinations last refused over a minute ago, so what it remembers stays bounded.
func (d *Daemon) logRefused(destination netip.AddrPort, err error) {
	last, _ := d.denied.Load(destination)
	if last, ok := last.(time.Time); ok && time.Since(last) <= time.Minute {
		return
	}

	d.denied.Range(func(key, value any) bool {
		if time.Since(value.(time.Time)) > time.Minute {
			d.denied.Delete(key)
		}

		return true
	})

	d.denied.Store(destination, time.Now())
	slog.Warn("refused a connection", "destination", destination, "err", err)
}

// listeningInside reports whether something listens on `port` at 127.0.0.1 or a wildcard address
// inside the namespace.
func (d *Daemon) listeningInside(port uint16) bool {
	listeners, err := d.ns.Listeners()
	if err != nil {
		return false
	}

	return slices.ContainsFunc(listeners, func(l sockdiag.Socket) bool {
		return l.Port == port &&
			(l.Address.IsUnspecified() || l.Address == api.Localhost)
	})
}

// listening lists the ports commands inside listen on, which include the ports the namespace's
// containers publish, as they're forwarded to localhost inside. The Docker API's own port isn't
// one.
func (d *Daemon) listening() []uint16 {
	listeners, err := d.ns.Listeners()
	if err != nil {
		return []uint16{}
	}

	d.mu.Lock()
	dockerPort := d.dockerRoute.InternalPort
	d.mu.Unlock()

	return listeningPorts(listeners, dockerPort)
}

// listeningPorts are the ports of `listeners`, but for `dockerPort`, the Docker API's.
func listeningPorts(listeners []sockdiag.Socket, dockerPort uint16) []uint16 {
	listeners = slices.DeleteFunc(
		slices.Clone(listeners),
		func(l sockdiag.Socket) bool { return dockerPort != 0 && l.Port == dockerPort },
	)

	ports := sockdiag.Ports(listeners)
	if ports == nil {
		ports = []uint16{}
	}

	return ports
}

// resolvConf is the host's resolv.conf: NETWORK_NAMESPACE_RESOLV_CONF, for tests, or
// /etc/resolv.conf.
func resolvConf() string {
	return cmp.Or(os.Getenv("NETWORK_NAMESPACE_RESOLV_CONF"), "/etc/resolv.conf")
}

// loopbackResolvers are the IPv4 loopback addresses among `resolvers`.
func loopbackResolvers(resolvers []netip.Addr) []netip.Addr {
	return slices.DeleteFunc(resolvers, func(address netip.Addr) bool {
		return !address.Is4() || !address.IsLoopback()
	})
}

// onOff writes `on` as "on" or "off", for the log.
func onOff(on bool) string {
	if on {
		return "on"
	}

	return "off"
}
