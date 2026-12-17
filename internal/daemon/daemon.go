//go:build linux

// Package daemon runs a network namespace: it starts the namespace, carries its routes, and
// applies updates to its spec.
package daemon

import (
	"cmp"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net"
	"net/netip"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gofrs/flock"

	"github.com/orianna-ai/network-namespace/internal/api"
	"github.com/orianna-ai/network-namespace/internal/dnsfilter"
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

	// gatewayIP is the address on the host's side of the link, which reaches the host.
	gatewayIP netip.Addr

	// ip is the namespace's address.
	ip netip.Addr

	// localhostIP is where connections to 127.0.0.1 inside go when nothing inside listens on
	// their port.
	localhostIP netip.Addr

	// dnsIP is where DNS queries to a loopback resolver go.
	dnsIP netip.Addr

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
	root paths.RootDir

	// closeOnce makes Close end the namespace once.
	closeOnce sync.Once

	// done is closed when the namespace has ended.
	done chan struct{}

	// policy decides where connections commands inside open may go.
	policy atomic.Pointer[firewall.Policy]

	// refusedMu guards refused.
	refusedMu sync.Mutex

	// refused is when each destination was last logged as refused.
	refused map[netip.AddrPort]time.Time

	// mu guards the fields below it.
	mu sync.Mutex

	// closed is whether Close has begun, after which the routes can't change.
	closed bool

	// spec is what the namespace should be.
	spec api.NamespaceSpec

	// running are the routes the namespace runs for each of its routes, by name, as
	// status.routes shows them.
	running map[string][]api.Route

	// docker serves the Docker API inside, or is nil without a route to Docker.
	docker *dockerproxy.Proxy

	// dockerRoute is the route docker serves.
	dockerRoute api.ToDocker

	// heldIP is the external IP the route to Docker uses, which the namespace holds, or nil
	// without a route to Docker.
	heldIP *heldIP

	// localhostFallback is whether the localhost fallback is on.
	localhostFallback bool

	// moved are the Docker objects a change that moved the route to Docker to another external IP
	// on the same Docker daemon left on the IP it moved off, for the change to remove once it has
	// succeeded, or nil.
	moved *movedObjects

	// insidePorts are the TCP ports listening inside when the namespace last looked, which its
	// from_host routes for every port forward.
	insidePorts []uint16

	// reopen is whether the namespace closed every host port after a failed restore, so the next
	// look opens its from_host routes' host ports again.
	reopen bool
}

// forwardInterval is how often the namespace looks for ports that start or stop listening inside,
// to open and close their host ports on from_host routes for every port. Get looks too, so a port
// get or wait sees listening is forwarded in that same answer; the interval only bounds how long a
// port nobody asked about waits for its host port, and how long a stopped one's stays open. A
// second keeps both short for a person, and costs one socket dump per namespace a second.
const forwardInterval = time.Second

// Start starts the namespace `name` in `root` as `spec` describes.
func Start(root paths.RootDir, name string, spec api.NamespaceSpec) (*Daemon, error) {
	spec = spec.WithDefaults()
	if err := spec.Validate(); err != nil {
		return nil, err
	}

	subnet := netip.MustParsePrefix(spec.Subnet).Masked()
	d := &Daemon{
		name:      name,
		root:      root,
		gatewayIP: subnet.Addr().Next(),
		refused:   map[netip.AddrPort]time.Time{},
		done:      make(chan struct{}),
	}
	d.ip = d.gatewayIP.Next()
	d.localhostIP = d.ip.Next()
	d.dnsIP = d.localhostIP.Next()
	d.policy.Store(&firewall.Policy{})

	ns, err := netns.Start(netns.Options{
		Address:           netip.PrefixFrom(d.ip, subnet.Bits()),
		Gateway:           d.gatewayIP,
		MTU:               spec.MTU,
		LocalhostFallback: d.localhostIP,
		Resolvers:         loopbackResolvers(firewall.ReadResolvers(resolvConf())),
		DNS:               d.dnsIP,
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

	d.stack, err = netstack.Start(tap, netstack.Options{
		Gateway:   netip.PrefixFrom(d.gatewayIP, subnet.Bits()),
		Addresses: []netip.Addr{d.localhostIP, d.dnsIP},
		MTU:       uint32(spec.MTU),
		Dial:      d.dial,
		Answer:    d.answer,
	})
	if err != nil {
		_ = tap.Close()

		ns.Close()

		return nil, fmt.Errorf("start the network stack: %w", err)
	}

	d.inbound = tcpproxy.NewInbound(ns)
	d.outbound = tcpproxy.NewOutbound(ns)

	d.spec = api.NamespaceSpec{Subnet: spec.Subnet, MTU: spec.MTU}
	if err := d.replace(spec); err != nil {
		d.Close()
		return nil, err
	}

	go func() {
		<-ns.Done()
		d.Close()
	}()

	go d.watch()

	return d, nil
}

// watch forwards the ports listening inside on the routes for every port, every forwardInterval,
// until the namespace ends.
func (d *Daemon) watch() {
	ticker := time.NewTicker(forwardInterval)
	defer ticker.Stop()

	for {
		select {
		case <-d.done:
			return
		case <-ticker.C:
			d.mu.Lock()
			if forwardsEveryPort(d.spec) || d.reopen {
				d.forward()
			}
			d.mu.Unlock()
		}
	}
}

// forward looks at the ports listening inside and, if they changed and a route forwards every
// port, opens and closes host ports to match. After a failed restore closed every host port, it
// opens them again whatever the ports. It returns the ports, or none if it can't list them. The
// caller holds d.mu.
func (d *Daemon) forward() []uint16 {
	ports, err := d.listening()
	if err != nil {
		return []uint16{}
	}

	if d.closed ||
		(!d.reopen && (!forwardsEveryPort(d.spec) || slices.Equal(ports, d.insidePorts))) {
		return ports
	}

	if err := d.update(d.spec, ports); err != nil {
		slog.Error("forward the ports listening inside", "ports", ports, "err", err)
	}

	return ports
}

// forwardsEveryPort reports whether `spec` has a from_host route for every port.
func forwardsEveryPort(spec api.NamespaceSpec) bool {
	for _, route := range spec.Routes {
		if route.FromHost != nil && route.FromHost.EveryPort() {
			return true
		}
	}

	return false
}

// Get describes the namespace: its spec, with its routes as given, and its status, with the
// routes it runs. It forwards the ports it lists as listening before it answers.
func (d *Daemon) Get() api.Namespace {
	d.mu.Lock()
	listening := d.forward()
	spec, running := d.spec, d.running
	d.mu.Unlock()

	return api.Namespace{
		Name:          d.name,
		NamespaceSpec: spec,
		Status: &api.NamespaceStatus{
			PID:            d.ns.PID(),
			IP:             d.ip.String(),
			GatewayIP:      d.gatewayIP.String(),
			Dir:            string(d.dir()),
			Routes:         running,
			ListeningPorts: listening,
		},
	}
}

// replace changes the namespace's routes to `spec`'s. `spec`'s other fields must be empty or what
// they are. If the change fails partway, the namespace goes back to its spec as it was.
func (d *Daemon) replace(spec api.NamespaceSpec) error {
	d.mu.Lock()
	defer d.mu.Unlock()

	spec, err := d.checkUpdate(spec)
	if err != nil {
		return err
	}

	return d.change(spec)
}

// AddRoutes adds `spec`'s routes to the namespace's as [api.NamespaceSpec.AddRoute] does, each in
// place of the route of its name. `spec`'s other fields must be empty or what they are, and the
// spec they make must be valid, as with at most one route to Docker. If the change fails partway,
// the namespace goes back to its spec as it was.
func (d *Daemon) AddRoutes(spec api.NamespaceSpec) error {
	d.mu.Lock()
	defer d.mu.Unlock()

	spec, err := d.checkUpdate(spec)
	if err != nil {
		return err
	}

	updated := d.spec
	updated.Routes = maps.Clone(d.spec.Routes)

	for _, name := range spec.RouteNames() {
		if err := d.addRoute(&updated, name, spec.Routes[name]); err != nil {
			return err
		}
	}

	if err := updated.Validate(); err != nil {
		return err
	}

	return d.change(updated)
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

// ErrNoRoute is returned when RemoveRoutes is given a name no route has.
var ErrNoRoute = errors.New("no route is named")

// RemoveRoutes removes the routes named `names`. It's an error, which changes nothing, if the
// namespace has no route of one of the names.
func (d *Daemon) RemoveRoutes(names []string) error {
	d.mu.Lock()
	defer d.mu.Unlock()

	if d.closed {
		return ErrClosed
	}

	spec := d.spec
	spec.Routes = maps.Clone(d.spec.Routes)

	for _, name := range names {
		if _, ok := spec.Routes[name]; !ok {
			return fmt.Errorf("%w %s", ErrNoRoute, name)
		}

		delete(spec.Routes, name)
	}

	return d.change(spec)
}

// change makes `spec` the namespace's spec. If that fails partway, the namespace goes back to
// its spec as it was. Once it has succeeded, it removes the Docker objects the route to Docker
// left on the external IP or Docker daemon it moved off. The caller holds d.mu.
func (d *Daemon) change(spec api.NamespaceSpec) error {
	ports := d.insidePorts
	if forwardsEveryPort(spec) {
		if listening, err := d.listening(); err == nil {
			ports = listening
		}
	}

	if err := d.update(spec, ports); err != nil {
		d.moved = nil
		return err
	}

	before := withDockerDefaults(d.spec.ToDocker())
	d.spec = spec

	d.removeMoved()
	d.removeDocker(before, withDockerDefaults(spec.ToDocker()))

	return nil
}

// update runs `spec`'s routes with `ports` listening inside. If that fails partway, the namespace
// goes back to its spec and the ports it saw as they were, which closes host ports it opened, so a
// port that changed is tried again on the next look. apply writes the forwards file last, so a
// failed update leaves it as it was, listing the host ports the namespace goes back to. If going
// back fails too, the namespace closes every host port, as some may listen that the file doesn't
// list, until the next look opens them again. The caller holds d.mu.
func (d *Daemon) update(spec api.NamespaceSpec, ports []uint16) error {
	previous := d.insidePorts
	d.insidePorts = ports

	if err := d.apply(spec); err != nil {
		d.insidePorts = previous
		if restoreErr := d.apply(d.spec); restoreErr != nil {
			slog.Error("restore the spec after a failed update: closing every host port",
				"err", restoreErr)
			d.closeHostPorts()
		}

		return err
	}

	d.reopen = false

	return nil
}

// closeHostPorts closes every host port into the namespace, shows its from_host routes with none
// in status.routes, and marks them for the next look to open again. The caller holds d.mu.
func (d *Daemon) closeHostPorts() {
	_, _ = d.inbound.Set(nil)
	d.running = runningRoutes(d.spec, nil, nil, d.dockerRoute)
	d.reopen = true
}

// addRoute adds `route` as `name` to `spec`, a copy of the namespace's spec, as
// [api.NamespaceSpec.AddRoute] does. It also refuses a host port that a running route of another
// name listens on, such as one the namespace picked.
func (d *Daemon) addRoute(spec *api.NamespaceSpec, name string, route api.Route) error {
	for _, other := range slices.Sorted(maps.Keys(d.running)) {
		if other != name && slices.ContainsFunc(d.running[other], route.Clashes) {
			return fmt.Errorf("host port %d is taken by route %s", route.FromHost.ExternalPort,
				other)
		}
	}

	return spec.AddRoute(name, route)
}

// withDockerDefaults is `route`, a route to Docker or nil, with its defaults filled in.
func withDockerDefaults(route *api.ToDocker) *api.ToDocker {
	if route == nil {
		return nil
	}

	docker := route.WithDefaults()

	return &docker
}

// apply makes the namespace's routes `spec`'s. The firewall and the status change only once
// everything else has.
func (d *Daemon) apply(spec api.NamespaceSpec) error {
	if err := d.setDocker(withDockerDefaults(spec.ToDocker())); err != nil {
		return err
	}

	names, fromHost := inboundRoutes(spec, d.insidePorts)

	listening, err := d.inbound.Set(fromHost)
	if err != nil {
		return err
	}

	running := runningRoutes(spec, names, listening, d.dockerRoute)

	if host := spec.HasRoute(api.KindToHost); host != d.localhostFallback {
		if err := d.ns.SetLocalhostFallback(host); err != nil {
			return fmt.Errorf("turn the localhost fallback %s: %w", onOff(host), err)
		}

		d.localhostFallback = host
	}

	if err := writeForwards(d.dir().ForwardsFile(), listening); err != nil {
		return fmt.Errorf("write the forwarded host ports: %w", err)
	}

	d.policy.Store(&firewall.Policy{
		Routes:    routesOf(running),
		Gateway:   d.gatewayIP,
		Localhost: d.localhostIP,
		DNS:       d.dnsIP,
		Resolvers: firewall.ReadResolvers(resolvConf()),
		IsHost:    firewall.IsHost,
		IsForwarded: func(port uint16) (bool, error) {
			return forwardedByOther(d.root, d.name, port)
		},
	})

	d.running = running

	return nil
}

// routesOf are all the routes in `running`, sorted by name.
func routesOf(running map[string][]api.Route) []api.Route {
	var routes []api.Route
	for _, name := range slices.Sorted(maps.Keys(running)) {
		routes = append(routes, running[name]...)
	}

	return routes
}

// inboundRoutes are the host ports `spec`'s from_host routes listen on, as Inbound.Set takes them,
// with `ports` listening inside, and the names of the routes they're for, in the same order: each
// route for a port, then, for each route for every port, one for each of `ports` that no route for
// a port carries.
func inboundRoutes(spec api.NamespaceSpec, ports []uint16) ([]string, []api.FromHost) {
	var (
		names    []string
		fromHost []api.FromHost
	)

	carried := map[uint16]bool{}

	for _, name := range spec.RouteNames() {
		if route := spec.Routes[name].FromHost; route != nil && !route.EveryPort() {
			names = append(names, name)
			fromHost = append(fromHost, *route)
			carried[route.InternalPort] = true
		}
	}

	for _, name := range spec.RouteNames() {
		route := spec.Routes[name].FromHost
		if route == nil || !route.EveryPort() {
			continue
		}

		for _, port := range ports {
			if !carried[port] {
				names = append(names, name)
				fromHost = append(fromHost, api.FromHost{
					ExternalIP:   route.ExternalIP,
					InternalPort: port,
				})
			}
		}
	}

	return names, fromHost
}

// runningRoutes are the routes the namespace runs for each of `spec`'s routes, by name.
// `listening` are the host ports Inbound.Set returned, and `names` the route each is for.
// `docker` is the running route to Docker.
func runningRoutes(
	spec api.NamespaceSpec,
	names []string,
	listening []api.FromHost,
	docker api.ToDocker,
) map[string][]api.Route {
	hostPorts := map[string][]api.FromHost{}
	for i, name := range names {
		hostPorts[name] = append(hostPorts[name], listening[i])
	}

	running := make(map[string][]api.Route, len(spec.Routes))
	for name, route := range spec.Routes {
		running[name] = realize(route, hostPorts[name], docker)
	}

	return running
}

// realize is the routes `route` runs. A from_host route runs one for each of `hostPorts`, sorted
// by the port inside, and a route to Docker runs `docker`. Any other runs one.
func realize(route api.Route, hostPorts []api.FromHost, docker api.ToDocker) []api.Route {
	switch {
	case route.FromHost != nil:
		routes := make([]api.Route, 0, len(hostPorts))
		for i := range hostPorts {
			routes = append(routes, api.Route{FromHost: &hostPorts[i]})
		}

		slices.SortFunc(routes, func(a, b api.Route) int {
			return cmp.Compare(a.FromHost.InternalPort, b.FromHost.InternalPort)
		})

		return routes
	case route.ToInternet != nil:
		internet := route.ToInternet.Realized()
		return []api.Route{{ToInternet: &internet}}
	case route.ToHost != nil:
		host := route.ToHost.Realized()
		return []api.Route{{ToHost: &host}}
	case route.ToDocker != nil:
		return []api.Route{{ToDocker: &docker}}
	default:
		return nil
	}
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

// Close ends the namespace and everything in it. It waits for a change to the routes in progress,
// and fails those that come after it with [ErrClosed], so none reopens a port or retakes a lock.
func (d *Daemon) Close() {
	d.closeOnce.Do(func() {
		d.mu.Lock()
		d.closed = true

		if d.inbound != nil {
			d.inbound.Close()
		}

		_ = os.Remove(d.dir().ForwardsFile())

		if d.docker != nil {
			d.docker.Close()
			d.docker.Remove()
		}

		if d.outbound != nil {
			d.outbound.RemoveAll()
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

// dir is the namespace's folder.
func (d *Daemon) dir() paths.NamespaceDir {
	return d.root.Namespace(d.name)
}

// Done is closed when the namespace has ended.
func (d *Daemon) Done() <-chan struct{} {
	return d.done
}

// listening lists the ports commands inside listen on, which include the ports the namespace's
// containers publish, as they're forwarded to localhost inside. The Docker API's own port isn't
// one. The caller holds d.mu.
func (d *Daemon) listening() ([]uint16, error) {
	listeners, err := d.ns.Listeners()
	if err != nil {
		return nil, err
	}

	return listeningPorts(listeners, d.dockerRoute.InternalPort), nil
}

// listeningPorts are the ports of `listeners`, but for `dockerPort`, the Docker API's.
func listeningPorts(listeners []sockdiag.Listener, dockerPort uint16) []uint16 {
	listeners = slices.DeleteFunc(
		slices.Clone(listeners),
		func(l sockdiag.Listener) bool { return dockerPort != 0 && l.Port == dockerPort },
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

// onOff writes `on` as "on" or "off", for an error message.
func onOff(on bool) string {
	if on {
		return "on"
	}

	return "off"
}

// dial opens a connection a command inside opened out of the namespace, as the firewall allows.
// A TCP connection to the localhost fallback comes here when the helper hadn't seen anything
// listen on its port inside; if something has started to since, the connection goes to it,
// whatever the routes to the host allow, as it never leaves the namespace.
func (d *Daemon) dial(network string, destination netip.AddrPort) (net.Conn, error) {
	if network == "tcp" && destination.Addr() == d.localhostIP &&
		d.listeningInside(destination.Port()) {
		return d.ns.Dial(destination.Port())
	}

	target, err := d.policy.Load().Target(network, destination)
	if err != nil {
		d.logRefused(destination, err)
		return nil, err
	}

	return net.DialTimeout(network, target.String(), 10*time.Second)
}

// logRefused logs a refused connection, once a minute for each destination. It forgets
// destinations last refused over a minute ago, so what it remembers stays bounded.
func (d *Daemon) logRefused(destination netip.AddrPort, err error) {
	d.refusedMu.Lock()
	defer d.refusedMu.Unlock()

	if last, ok := d.refused[destination]; ok && time.Since(last) <= time.Minute {
		return
	}

	maps.DeleteFunc(d.refused, func(_ netip.AddrPort, last time.Time) bool {
		return time.Since(last) > time.Minute
	})

	d.refused[destination] = time.Now()
	slog.Warn("refused a connection", "destination", destination, "err", err)
}

// listeningInside reports whether something listens on `port` at 127.0.0.1 or a wildcard address
// inside the namespace.
func (d *Daemon) listeningInside(port uint16) bool {
	listeners, err := d.ns.Listeners()
	if err != nil {
		return false
	}

	return slices.ContainsFunc(listeners, func(l sockdiag.Listener) bool {
		return l.Port == port && l.AcceptsLocalhost()
	})
}

// answer answers a DNS query a command inside sends to port 53 about a name a route to the
// internet blocks, with NXDOMAIN, so that it never leaves the namespace. It's nil for any other
// datagram.
func (d *Daemon) answer(destination netip.AddrPort, datagram []byte) []byte {
	if destination.Port() != dnsfilter.Port {
		return nil
	}

	domains := d.policy.Load().BlockedDomains()
	if len(domains) == 0 {
		return nil
	}

	return dnsfilter.Reply(datagram, domains)
}

// setDocker serves the Docker API inside as `route` says, or stops serving it if `route` is nil. A
// proxy that stays the same keeps serving. A proxy that replaces another keeps its forwards, so the
// ports of running containers stay forwarded across a change, or a failed update's rollback. A
// route's external IP is locked while the namespace uses it, so another namespace can't, and stays
// locked once the route is removed, until removeDocker has removed its containers. A route that
// names none keeps the one the namespace holds, or gets a free one. A route that moves to another
// external IP on the same Docker daemon notes the namespace's objects for change to remove, as
// listIfMoved says.
func (d *Daemon) setDocker(route *api.ToDocker) error {
	if route != nil && d.docker != nil && sameDocker(*route, d.dockerRoute) {
		return nil
	}

	if route == nil {
		d.closeDocker()
		d.outbound.RemoveAll()

		return nil
	}

	held, err := d.lockExternalIP(route)
	if err != nil {
		return err
	}

	proxy, err := dockerproxy.New(d.name, held.ip, route.DockerHost, d.outbound)
	if err != nil {
		d.releaseIfNew(held)
		return err
	}

	previous := d.dockerRoute
	d.closeDocker()
	d.listIfMoved(proxy, previous, route.DockerHost, held.ip)

	listener, err := d.ns.Listen(fmt.Sprintf("127.0.0.1:%d", route.InternalPort))
	if err != nil {
		proxy.Discard()
		d.releaseIfNew(held)

		return fmt.Errorf("listen for Docker inside: %w", err)
	}

	d.setIPLock(held)

	running := *route
	running.ExternalIP = held.ip.String()

	d.docker = proxy
	d.docker.Start(listener)
	d.dockerRoute = running

	return nil
}

// listIfMoved notes the namespace's Docker objects, listed through `proxy`, if it moves the route
// to Docker `previous` ran to another external IP, `ip`, on the same Docker daemon, `dockerHost`,
// as they publish on the IP the namespace leaves. change removes them once the change has
// succeeded, as a change that fails goes back to that IP. It runs once the old proxy has closed
// and before the new one serves, so it notes only objects created through the old one. A route
// moved to another daemon has its objects removed by removeDocker instead, as they're on the
// daemon it leaves.
func (d *Daemon) listIfMoved(
	proxy *dockerproxy.Proxy,
	previous api.ToDocker,
	dockerHost string,
	ip netip.Addr,
) {
	if previous.DockerHost == dockerHost && previous.ExternalIP != ip.String() {
		d.moved = &movedObjects{proxy: proxy, objects: proxy.Objects()}
	}
}

// removeMoved removes the Docker objects listIfMoved noted, if it noted any.
func (d *Daemon) removeMoved() {
	if d.moved != nil {
		d.moved.proxy.RemoveObjects(d.moved.objects)
		d.moved = nil
	}
}

// movedObjects are the Docker objects a route to Docker had on the external IP it moved off, with
// a proxy to the Docker daemon that has them.
type movedObjects struct {
	// proxy reaches the Docker daemon.
	proxy *dockerproxy.Proxy

	// objects are the objects.
	objects dockerproxy.Objects
}

// releaseIfNew releases `held`, unless it's the IP the namespace holds.
func (d *Daemon) releaseIfNew(held *heldIP) {
	if held != d.heldIP {
		_ = held.lock.Close()
	}
}

// removeDocker removes the namespace's containers, volumes and networks from the Docker daemon of
// `before`, the route to Docker it had, once a change has removed that route or moved it to
// another daemon. Without a route to Docker, it then releases the external IP, which those
// containers published on until now.
func (d *Daemon) removeDocker(before, after *api.ToDocker) {
	if before == nil || (after != nil && after.DockerHost == before.DockerHost) {
		return
	}

	proxy, err := dockerproxy.New(d.name, netip.Addr{}, before.DockerHost, d.outbound)
	if err != nil {
		slog.Error("remove the namespace's Docker objects", "err", err)
	} else {
		proxy.Remove()
		proxy.Discard()
	}

	if after == nil {
		d.setIPLock(nil)
	}
}

// closeDocker stops serving the Docker API inside, if it's served.
func (d *Daemon) closeDocker() {
	if d.docker != nil {
		d.docker.Close()
		d.docker, d.dockerRoute = nil, api.ToDocker{}
	}
}

// sameDocker reports whether `route` is the route to Docker `running` runs: the same, or the same
// but for the external IP `running` picked.
func sameDocker(route, running api.ToDocker) bool {
	if route.ExternalIP == "" {
		route.ExternalIP = running.ExternalIP
	}

	return route == running
}

// firstPickedIP and lastPickedIP bound the external IPs a route to Docker that names none picks
// from.
var (
	firstPickedIP = netip.MustParseAddr("127.0.0.2")
	lastPickedIP  = netip.MustParseAddr("127.0.255.254")
)

// heldIP is an external IP the namespace holds, with the lock that reserves it.
type heldIP struct {
	// lock reserves ip for the namespace.
	lock *flock.Flock

	// ip is the external IP.
	ip netip.Addr
}

// lockExternalIP reserves `route`'s external IP for this namespace, unless it holds it already,
// and returns it with the lock to hold while `route` is the route to Docker. A route that names
// no IP keeps the one the namespace holds, or gets the first free one. Docker, not the daemon,
// binds the ports containers publish on the external IP, so two namespaces sharing one would never
// see a bind fail.
func (d *Daemon) lockExternalIP(route *api.ToDocker) (*heldIP, error) {
	if route.ExternalIP != "" {
		ip := netip.MustParseAddr(route.ExternalIP)

		held, err := d.tryLockIP(ip)
		if errors.Is(err, errIPTaken) {
			err = fmt.Errorf(
				"docker external_ip %s is another namespace's: give each namespace its own",
				ip,
			)
		}

		return held, err
	}

	if d.heldIP != nil {
		return d.heldIP, nil
	}

	for ip := firstPickedIP; ip.Compare(lastPickedIP) <= 0; ip = ip.Next() {
		held, err := d.tryLockIP(ip)
		if err == nil {
			return held, nil
		}

		if !errors.Is(err, errIPTaken) {
			return nil, err
		}
	}

	return nil, fmt.Errorf("no free docker external_ip from %s to %s",
		firstPickedIP, lastPickedIP)
}

// errIPTaken is returned when another namespace holds an external IP.
var errIPTaken = errors.New("another namespace holds the IP")

// tryLockIP locks `ip` for this namespace, unless it holds it already, and returns it with the
// lock, or errIPTaken if another namespace holds it.
func (d *Daemon) tryLockIP(ip netip.Addr) (*heldIP, error) {
	if d.heldIP != nil && d.heldIP.ip == ip {
		return d.heldIP, nil
	}

	dir := d.root.IP(ip)
	if err := os.MkdirAll(string(dir), 0o700); err != nil {
		return nil, err
	}

	lock := flock.New(dir.LockFile())

	locked, err := lock.TryLock()
	if err != nil {
		_ = lock.Close()
		return nil, fmt.Errorf("lock %s: %w", ip, err)
	}

	if !locked {
		_ = lock.Close()
		return nil, errIPTaken
	}

	return &heldIP{lock: lock, ip: ip}, nil
}

// setIPLock holds `held`, which may be nil, and releases the IP it held before if that's another.
func (d *Daemon) setIPLock(held *heldIP) {
	if d.heldIP != nil && d.heldIP != held {
		_ = d.heldIP.lock.Close()
	}

	d.heldIP = held
}

// Exec starts `command` inside, in `dir`, on `stdio`, with the environment env makes of `env`.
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

// env is a command's environment inside: `env` with NETWORK_NAMESPACE set to the namespace's
// name, and with a route to Docker, DOCKER_HOST served inside on `dockerPort`.
func (d *Daemon) env(env []string, dockerPort uint16) []string {
	env = setEnv(env, "NETWORK_NAMESPACE", d.name)

	if dockerPort == 0 {
		return env
	}

	return setEnv(env, "DOCKER_HOST", fmt.Sprintf("tcp://127.0.0.1:%d", dockerPort))
}

// setEnv is `env` with `key` set to `value`, in place of any value it had.
func setEnv(env []string, key, value string) []string {
	result := slices.DeleteFunc(
		slices.Clone(env),
		func(kv string) bool { return strings.HasPrefix(kv, key+"=") },
	)

	return append(result, key+"="+value)
}
