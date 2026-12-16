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
	Dial(port uint16) (net.Conn, error)
	Listen(address string) (net.Listener, error)
}

// inboundPort is a host port that reaches a port inside the namespace.
type inboundPort struct {
	// route is the route the port carries, with the host port it listens on.
	route api.FromHost

	// listener listens on the host port.
	listener net.Listener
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
// that stays keeps listening, with its connections; a route with no host port keeps the host port
// it had before for the same port inside. When a new one can't listen, nothing changes, except
// where a route moves a host port to another address: the old address closes before the new one
// listens, and if that fails and the old one can't listen again either, the error says so.
func (p *Inbound) Set(routes []api.FromHost) ([]api.FromHost, error) {
	p.mu.Lock()
	defer p.mu.Unlock()

	listening := make([]api.FromHost, len(routes))
	kept := map[netip.AddrPort]bool{}
	retarget := map[netip.AddrPort]uint16{}

	var added []int

	for i, route := range routes {
		route.ExternalIP = cmp.Or(route.ExternalIP, api.DefaultExternalIP)

		existing := p.match(route, kept)
		if existing == nil {
			listening[i] = route
			added = append(added, i)

			continue
		}

		key := hostAddress(existing.route)
		kept[key] = true
		retarget[key] = route.InternalPort
		listening[i] = existing.route
		listening[i].InternalPort = route.InternalPort
	}

	removed := map[netip.AddrPort]*inboundPort{}

	for key, existing := range p.ports {
		if !kept[key] {
			removed[key] = existing
		}
	}

	// A new route on the port of one being removed, at another address, may not be able to listen
	// until that one closes, so it listens last.
	var now, moves []int

	for _, i := range added {
		if onPort(removed, listening[i].ExternalPort) {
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
		o, err := listen(listening[i])
		if err != nil {
			closeOpened()
			return nil, err
		}

		listening[i] = o.route
		opened = append(opened, o)
	}

	var moved []netip.AddrPort

	for _, i := range moves {
		for key, existing := range removed {
			if key.Port() == listening[i].ExternalPort && !slices.Contains(moved, key) {
				_ = existing.listener.Close()

				moved = append(moved, key)
			}
		}

		o, err := listen(listening[i])
		if err != nil {
			closeOpened()

			return nil, errors.Join(err, p.reopen(moved, removed))
		}

		listening[i] = o.route
		opened = append(opened, o)
	}

	for key, existing := range removed {
		_ = existing.listener.Close()

		delete(p.ports, key)
	}

	for key, port := range retarget {
		p.ports[key].route.InternalPort = port
	}

	for _, o := range opened {
		key := hostAddress(o.route)
		p.ports[key] = o

		go serve(o.listener, p.dialer(key))
	}

	return listening, nil
}

// reopen listens again on the host ports `keys` of `removed`, which a failed Set closed, and
// returns what it couldn't reopen.
func (p *Inbound) reopen(keys []netip.AddrPort, removed map[netip.AddrPort]*inboundPort) error {
	var errs []error

	for _, key := range keys {
		o, err := listen(removed[key].route)
		if err != nil {
			delete(p.ports, key)

			errs = append(errs, fmt.Errorf("the route it replaced is gone: %w", err))

			continue
		}

		p.ports[key] = o

		go serve(o.listener, p.dialer(key))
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

	return &inboundPort{route: route, listener: listener}, nil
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

// serve accepts connections on `listener` until it closes, and pipes each one to a connection
// `dial` opens.
func serve(listener net.Listener, dial func() (net.Conn, error)) {
	for {
		client, err := listener.Accept()
		if err != nil {
			if !errors.Is(err, net.ErrClosed) {
				slog.Error("accept", "address", listener.Addr(), "err", err)
			}

			return
		}

		go func() {
			defer client.Close()

			upstream, err := dial()
			if err != nil {
				return
			}
			defer upstream.Close()

			netstack.Pipe(client, upstream)
		}()
	}
}
