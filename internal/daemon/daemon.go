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
	root string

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

	// routes are the spec's routes as they run, with the host ports inbound routes listen on: one
	// for each of spec's routes, in the same order.
	routes []api.Route

	// docker serves the Docker API inside, or is nil without a route to Docker.
	docker *dockerproxy.Proxy

	// dockerRoute is the route docker serves.
	dockerRoute api.ToDocker

	// heldIP is the external IP the route to Docker uses, which the namespace holds, or nil
	// without a route to Docker.
	heldIP *heldIP

	// localhostFallback is whether the localhost fallback is on.
	localhostFallback bool
}

// Start starts the namespace `name` in `root` as `spec` describes.
func Start(root, name string, spec api.NamespaceSpec) (*Daemon, error) {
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

// Get describes the namespace: its routes as they run, with the host ports, external IP and Docker
// daemon they picked filled in, and its status.
func (d *Daemon) Get() api.Namespace {
	d.mu.Lock()
	spec := d.spec
	spec.Routes = d.routes
	d.mu.Unlock()

	return api.Namespace{
		Name:          d.name,
		NamespaceSpec: spec,
		Status: &api.NamespaceStatus{
			PID:            d.ns.PID(),
			IP:             d.ip.String(),
			GatewayIP:      d.gatewayIP.String(),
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

	return d.change(spec.WithDefaultBlocks())
}

// AddRoutes adds `spec`'s routes to the namespace's as [api.NamespaceSpec.AddRoute] does. `spec`'s
// other fields must be empty or what they are. If the change fails partway, the namespace goes back
// to its spec as it was.
func (d *Daemon) AddRoutes(spec api.NamespaceSpec) error {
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

	return spec.WithDefaults().WithoutDuplicates(), nil
}

// ErrClosed is returned when the routes are changed once the namespace has begun to end.
var ErrClosed = errors.New("the namespace is ending")

// ErrNoRoute is returned when no route matches the one RemoveRoutes is given.
var ErrNoRoute = errors.New("no route matches")

// RemoveRoutes removes the routes whose key fields match `filter`'s, as [api.Route.MatchesKey]
// has it, or, if `filter` gives values of a list field, removes just those values from them. An
// inbound route whose host port was picked matches the port it picked, too. It's an error if no
// route matches, or if a matching route has a setting other than one `filter` gives.
func (d *Daemon) RemoveRoutes(filter api.Route) error {
	d.mu.Lock()
	defer d.mu.Unlock()

	if d.closed {
		return ErrClosed
	}

	spec, matched := d.spec, false
	spec.Routes = []api.Route{}

	for i, route := range d.spec.Routes {
		running := d.routes[i]

		if !route.MatchesKey(filter) && !running.MatchesKey(filter) {
			spec.Routes = append(spec.Routes, route)
			continue
		}

		if route.CheckSettings(filter) != nil {
			if err := running.CheckSettings(filter); err != nil {
				return err
			}
		}

		matched = true

		if filter.HasListValues() {
			spec.Routes = append(spec.Routes, route.WithoutValues(filter))
		}
	}

	if !matched {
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

	before := d.spec.ToDocker()
	d.spec = spec

	d.removeDocker(before, spec.ToDocker())

	return nil
}

// addRoute adds `route` to `spec`, a copy of the namespace's spec, as [api.NamespaceSpec.AddRoute]
// does, except that it replaces an inbound route on the host port that route listens on, even if
// the spec left the port to be picked.
func (d *Daemon) addRoute(spec *api.NamespaceSpec, route api.Route) {
	clashes := func(running api.Route) bool { return running.Clashes(route) }

	if i := slices.IndexFunc(d.routes, clashes); i >= 0 &&
		spec.Routes[i].Key() != route.Key() {
		spec.Routes[i] = route
		return
	}

	spec.AddRoute(route)
}

// apply makes the namespace's routes `spec`'s. The firewall and the status change only once
// everything else has.
func (d *Daemon) apply(spec api.NamespaceSpec) error {
	if err := d.setDocker(spec.ToDocker()); err != nil {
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

		if route.ToDocker != nil {
			running := d.dockerRoute
			route.ToDocker = &running
		}

		routes[i] = route
	}

	if host := spec.HasRoute(api.KindToHost); host != d.localhostFallback {
		if err := d.ns.SetLocalhostFallback(host); err != nil {
			return fmt.Errorf("turn the localhost fallback %s: %w", onOff(host), err)
		}

		d.localhostFallback = host
	}

	d.policy.Store(&firewall.Policy{
		Routes:    spec.Routes,
		Gateway:   d.gatewayIP,
		Localhost: d.localhostIP,
		DNS:       d.dnsIP,
		Resolvers: firewall.ReadResolvers(resolvConf()),
		IsHost:    firewall.IsHost,
	})

	d.routes = routes

	return nil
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

// Done is closed when the namespace has ended.
func (d *Daemon) Done() <-chan struct{} {
	return d.done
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

	target, err := d.policy.Load().Target(destination)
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
// names none keeps the one the namespace holds, or gets a free one.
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

	d.closeDocker()

	listener, err := d.ns.Listen(fmt.Sprintf("127.0.0.1:%d", route.InternalPort))
	if err != nil {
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

	if err := os.MkdirAll(paths.IPDir(d.root, ip.String()), 0o700); err != nil {
		return nil, err
	}

	lock := flock.New(paths.IPLockFile(d.root, ip.String()))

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
// name, and with a route to Docker, DOCKER_HOST served inside on `dockerPort`, and
// COMPOSE_PROJECT_NAME the namespace's, unless `env` sets it.
func (d *Daemon) env(env []string, dockerPort uint16) []string {
	env = setEnv(env, "NETWORK_NAMESPACE", d.name)

	if dockerPort == 0 {
		return env
	}

	if !slices.ContainsFunc(env, isComposeProjectName) {
		env = setEnv(env, "COMPOSE_PROJECT_NAME", composeProjectName(d.name))
	}

	return setEnv(env, "DOCKER_HOST", fmt.Sprintf("tcp://127.0.0.1:%d", dockerPort))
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
