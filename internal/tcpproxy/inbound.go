//go:build linux || darwin

// Package tcpproxy carries TCP connections across the namespace's boundary: Inbound listens on
// host ports and connects to ports inside, and Outbound listens on ports inside and connects to the
// host.
package tcpproxy

import (
	"cmp"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/netip"
	"slices"
	"strconv"
	"sync"

	"github.com/orianna-ai/network-namespace/internal/api"
	"github.com/orianna-ai/network-namespace/internal/netstack"
)

// Network is the network inside a namespace, which the proxies dial and listen in.
type Network interface {
	// Dial connects to `port` on localhost inside.
	Dial(port uint16) (net.Conn, error)

	// Listen listens on the TCP `address` inside.
	Listen(address string) (net.Listener, error)
}

// inboundPort is a host port that reaches a port inside the namespace.
type inboundPort struct {
	// route is the route the port carries, with the host port it listens on.
	route api.FromHost

	// listener listens on the host port.
	listener net.Listener

	// mu guards conns and closed.
	mu sync.Mutex

	// conns are the connections open through the port, on both sides.
	conns map[net.Conn]bool

	// closed is whether the port was closed, after which it closes each connection it's given.
	closed bool
}

// Inbound carries a namespace's from_host routes: host ports that reach ports inside.
type Inbound struct {
	// network is the network inside the namespace, which the routes reach.
	network Network

	// mu guards ports.
	mu sync.Mutex

	// ports are the host ports listening, by address and port.
	ports map[netip.AddrPort]*inboundPort
}

// NewInbound returns an inbound proxy into `network`.
func NewInbound(network Network) *Inbound {
	return &Inbound{network: network, ports: map[netip.AddrPort]*inboundPort{}}
}

// Set makes the proxied ports `routes`, and returns them as they listen, in the same order. A port
// that stays keeps listening, with its connections, and a port removed closes its connections. A
// route with no host port keeps the host port it had before for the same port inside. When a new
// one can't listen, nothing changes, except where a route moves a host port to another address:
// the old address closes before the new one listens, and if that fails and the old one can't
// listen again either, the error says so.
func (p *Inbound) Set(routes []api.FromHost) ([]api.FromHost, error) {
	p.mu.Lock()
	defer p.mu.Unlock()

	plan := p.plan(routes)

	opened, err := p.listenAll(plan)
	if err != nil {
		return nil, err
	}

	p.commit(plan, opened)

	return plan.listening, nil
}

// inboundPlan is how Set changes the ports: the routes as they'll listen, and which ports are new,
// stay or go.
type inboundPlan struct {
	// listening are the routes as they'll listen, in Set's order.
	listening []api.FromHost

	// added are the indexes in listening of the routes that need a port of their own.
	added []int

	// retarget maps each port that stays to the port inside it reaches from now on.
	retarget map[netip.AddrPort]uint16

	// removed are the ports that go, by address and port.
	removed map[netip.AddrPort]*inboundPort
}

// plan matches `routes` with the ports listening: a route keeps a port that already carries it,
// and the ports no route keeps are removed.
func (p *Inbound) plan(routes []api.FromHost) *inboundPlan {
	plan := &inboundPlan{
		listening: make([]api.FromHost, len(routes)),
		retarget:  map[netip.AddrPort]uint16{},
		removed:   map[netip.AddrPort]*inboundPort{},
	}

	kept := map[netip.AddrPort]bool{}

	for i, route := range routes {
		route.ExternalIP = cmp.Or(route.ExternalIP, api.DefaultExternalIP)

		existing := p.match(route, kept)
		if existing == nil {
			plan.listening[i] = route
			plan.added = append(plan.added, i)

			continue
		}

		key := hostAddress(existing.route)
		kept[key] = true
		plan.retarget[key] = route.InternalPort
		plan.listening[i] = existing.route
		plan.listening[i].InternalPort = route.InternalPort
	}

	for key, existing := range p.ports {
		if !kept[key] {
			plan.removed[key] = existing
		}
	}

	return plan
}

// listenAll opens the ports `plan` adds, and returns them. A new route on the port of one being
// removed, at another address, may not be able to listen until that one closes, so those listen
// last, each once the ports it replaces have closed. If one can't listen, it closes the ports it
// opened, reopens those it closed, and returns why.
func (p *Inbound) listenAll(plan *inboundPlan) ([]*inboundPort, error) {
	var now, moves []int

	for _, i := range plan.added {
		if onPort(plan.removed, plan.listening[i].ExternalPort) {
			moves = append(moves, i)
		} else {
			now = append(now, i)
		}
	}

	var opened []*inboundPort

	closeOpened := func() {
		for _, o := range opened {
			_ = o.listener.Close()
		}
	}

	for _, i := range now {
		o, err := listen(plan.listening[i])
		if err != nil {
			closeOpened()
			return nil, err
		}

		plan.listening[i] = o.route
		opened = append(opened, o)
	}

	var moved []netip.AddrPort

	for _, i := range moves {
		for key, existing := range plan.removed {
			if key.Port() == plan.listening[i].ExternalPort && !slices.Contains(moved, key) {
				_ = existing.listener.Close()

				moved = append(moved, key)
			}
		}

		o, err := listen(plan.listening[i])
		if err != nil {
			closeOpened()

			return nil, errors.Join(err, p.reopen(moved, plan.removed))
		}

		plan.listening[i] = o.route
		opened = append(opened, o)
	}

	return opened, nil
}

// commit closes the ports `plan` removes, retargets those that stay, and serves `opened`.
func (p *Inbound) commit(plan *inboundPlan, opened []*inboundPort) {
	for key, existing := range plan.removed {
		existing.close()

		delete(p.ports, key)
	}

	for key, port := range plan.retarget {
		p.ports[key].route.InternalPort = port
	}

	for _, o := range opened {
		key := hostAddress(o.route)
		p.ports[key] = o

		go serve(o.listener, o.handler(p.dialer(key)))
	}
}

// reopen listens again on the host ports `keys` of `removed`, which a failed Set closed, and
// returns what it couldn't reopen.
func (p *Inbound) reopen(keys []netip.AddrPort, removed map[netip.AddrPort]*inboundPort) error {
	var errs []error

	for _, key := range keys {
		o, err := listen(removed[key].route)
		if err != nil {
			delete(p.ports, key)
			removed[key].close()

			errs = append(errs, fmt.Errorf("the route it replaced is gone: %w", err))

			continue
		}

		removed[key].listener = o.listener
		p.ports[key] = removed[key]

		go serve(o.listener, removed[key].handler(p.dialer(key)))
	}

	return errors.Join(errs...)
}

// listen listens on the host port of `route`, and returns it with the port it listens on.
func listen(route api.FromHost) (*inboundPort, error) {
	listener, err := net.Listen(
		"tcp",
		net.JoinHostPort(route.ExternalIP, strconv.Itoa(int(route.ExternalPort))),
	)
	if err != nil {
		return nil, fmt.Errorf(
			"route %s:%d -> %d: %w",
			route.ExternalIP,
			route.ExternalPort,
			route.InternalPort,
			err,
		)
	}

	route.ExternalPort = uint16(listener.Addr().(*net.TCPAddr).Port)

	return &inboundPort{route: route, listener: listener, conns: map[net.Conn]bool{}}, nil
}

// onPort reports whether one of `ports` listens on the host port `port`, which isn't 0.
func onPort(ports map[netip.AddrPort]*inboundPort, port uint16) bool {
	for key := range ports {
		if port != 0 && key.Port() == port {
			return true
		}
	}

	return false
}

// hostAddress is the host address and port `route` listens on.
func hostAddress(route api.FromHost) netip.AddrPort {
	address, _ := netip.ParseAddr(route.ExternalIP)

	return netip.AddrPortFrom(address, route.ExternalPort)
}

// match finds the existing port `route` describes that isn't already kept: the one on its host
// address and port, or with no host port, one on its address to the same port.
func (p *Inbound) match(route api.FromHost, kept map[netip.AddrPort]bool) *inboundPort {
	if route.ExternalPort != 0 {
		key := hostAddress(route)
		if existing, ok := p.ports[key]; ok && !kept[key] {
			return existing
		}

		return nil
	}

	for key, existing := range p.ports {
		if !kept[key] && key.Addr() == hostAddress(route).Addr() &&
			existing.route.InternalPort == route.InternalPort {
			return existing
		}
	}

	return nil
}

// dialer dials the port inside that the host address `key` reaches now.
func (p *Inbound) dialer(key netip.AddrPort) func() (net.Conn, error) {
	return func() (net.Conn, error) {
		p.mu.Lock()
		existing, ok := p.ports[key]

		var internalPort uint16
		if ok {
			internalPort = existing.route.InternalPort
		}
		p.mu.Unlock()

		if !ok {
			return nil, net.ErrClosed
		}

		return p.network.Dial(internalPort)
	}
}

// Close closes every port.
func (p *Inbound) Close() {
	_, _ = p.Set(nil)
}

// serve accepts connections on `listener` until it closes, and handles each one with `handle`.
func serve(listener net.Listener, handle func(client net.Conn)) {
	for {
		client, err := listener.Accept()
		if err != nil {
			if !errors.Is(err, net.ErrClosed) {
				slog.Error("accept", "address", listener.Addr(), "err", err)
			}

			return
		}

		go handle(client)
	}
}

// dialAndPipe pipes `client` to a connection `dial` opens, until both close.
func dialAndPipe(client net.Conn, dial func() (net.Conn, error)) {
	defer client.Close()

	upstream, err := dial()
	if err != nil {
		return
	}
	defer upstream.Close()

	netstack.Pipe(client, upstream)
}

// handler pipes each connection to the port to a connection `dial` opens.
func (o *inboundPort) handler(dial func() (net.Conn, error)) func(client net.Conn) {
	return func(client net.Conn) { o.pipe(client, dial) }
}

// pipe pipes `client` to a connection `dial` opens, until both close or the port does.
func (o *inboundPort) pipe(client net.Conn, dial func() (net.Conn, error)) {
	if !o.track(client) {
		return
	}
	defer o.untrack(client)

	upstream, err := dial()
	if err != nil {
		return
	}

	if !o.track(upstream) {
		return
	}
	defer o.untrack(upstream)

	netstack.Pipe(client, upstream)
}

// track adds `conn` to the port's connections, or, if the port was closed, closes it and reports
// false.
func (o *inboundPort) track(conn net.Conn) bool {
	o.mu.Lock()
	defer o.mu.Unlock()

	if o.closed {
		_ = conn.Close()
		return false
	}

	o.conns[conn] = true

	return true
}

// untrack closes `conn`, and removes it from the port's connections.
func (o *inboundPort) untrack(conn net.Conn) {
	o.mu.Lock()
	defer o.mu.Unlock()

	_ = conn.Close()

	delete(o.conns, conn)
}

// close stops listening, and closes the connections open through the port.
func (o *inboundPort) close() {
	_ = o.listener.Close()

	o.mu.Lock()
	defer o.mu.Unlock()

	o.closed = true

	for conn := range o.conns {
		_ = conn.Close()
	}
}
