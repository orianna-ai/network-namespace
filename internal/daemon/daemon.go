//go:build linux

// Package daemon runs a network namespace: it starts the namespace, carries its routes, and
// applies updates to its spec.
package daemon

import (
	"cmp"
	"fmt"
	"net/netip"
	"os"
	"slices"
	"sync"
	"sync/atomic"
	"time"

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
