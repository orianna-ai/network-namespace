// Package tcpproxy carries TCP connections across the namespace's boundary: Inbound listens on
// host ports and connects to ports inside, and Outbound listens on ports inside and connects to the
// host.
package tcpproxy

import (
	"errors"
	"fmt"
	"log/slog"
	"net"
	"strconv"
	"sync"

	"github.com/orianna-ai/network-namespace/internal/api"
	"github.com/orianna-ai/network-namespace/internal/netstack"
)

// Namespace is what the proxies need from a running namespace.
type Namespace interface {
	Dial(port uint16) (net.Conn, error)
	Listen(address string) (net.Listener, error)
}

// inboundPort is a host port that reaches a port inside the namespace.
type inboundPort struct {
	route    api.FromHost
	listener net.Listener
}

// Inbound carries a namespace's from_host routes: host ports that reach ports inside.
type Inbound struct {
	namespace Namespace
	mu        sync.Mutex
	ports     map[uint16]*inboundPort
}

// NewInbound returns an inbound proxy for `namespace`.
func NewInbound(namespace Namespace) *Inbound {
	return &Inbound{namespace: namespace, ports: map[uint16]*inboundPort{}}
}

// Set makes the proxied ports `routes`, and returns them as they listen, in the same order. A port
// that stays keeps listening, with its connections; a route with no host port keeps the host port
// it had before for the same port inside. When a new one can't listen, nothing changes.
func (p *Inbound) Set(routes []api.FromHost) ([]api.FromHost, error) {
	p.mu.Lock()
	defer p.mu.Unlock()

	listening := make([]api.FromHost, len(routes))
	kept := map[uint16]bool{}
	retarget := map[uint16]uint16{}

	var added []int

	for i, route := range routes {
		if route.ExternalIP == "" {
			route.ExternalIP = "0.0.0.0"
		}

		existing := p.match(route, kept)
		if existing == nil {
			listening[i] = route
			added = append(added, i)

			continue
		}

		kept[existing.route.ExternalPort] = true
		retarget[existing.route.ExternalPort] = route.InternalPort
		listening[i] = existing.route
		listening[i].InternalPort = route.InternalPort
	}

	// A route that moves an existing host port to another address must close it first.
	for _, i := range added {
		externalPort := listening[i].ExternalPort
		if existing, ok := p.ports[externalPort]; ok && externalPort != 0 && !kept[externalPort] {
			_ = existing.listener.Close()

			delete(p.ports, externalPort)
		}
	}

	var opened []*inboundPort

	for _, i := range added {
		route := listening[i]

		listener, err := net.Listen(
			"tcp",
			net.JoinHostPort(route.ExternalIP, strconv.Itoa(int(route.ExternalPort))),
		)
		if err != nil {
			for _, o := range opened {
				_ = o.listener.Close()
			}

			return nil, fmt.Errorf(
				"route %s:%d -> %d: %w",
				route.ExternalIP,
				route.ExternalPort,
				route.InternalPort,
				err,
			)
		}

		route.ExternalPort = uint16(listener.Addr().(*net.TCPAddr).Port)
		listening[i] = route
		opened = append(opened, &inboundPort{route: route, listener: listener})
	}

	for port, existing := range p.ports {
		if !kept[port] {
			_ = existing.listener.Close()

			delete(p.ports, port)
		} else {
			existing.route.InternalPort = retarget[port]
		}
	}

	for _, o := range opened {
		p.ports[o.route.ExternalPort] = o
		go serve(o.listener, p.dialer(o.route.ExternalPort))
	}

	return listening, nil
}

// match finds the existing port `route` describes that isn't already kept: the one on its host
// port and address, or with no host port, one on its address to the same port.
func (p *Inbound) match(route api.FromHost, kept map[uint16]bool) *inboundPort {
	if route.ExternalPort != 0 {
		if existing, ok := p.ports[route.ExternalPort]; ok &&
			existing.route.ExternalIP == route.ExternalIP &&
			!kept[route.ExternalPort] {
			return existing
		}

		return nil
	}

	for port, existing := range p.ports {
		if !kept[port] && existing.route.ExternalIP == route.ExternalIP &&
			existing.route.InternalPort == route.InternalPort {
			return existing
		}
	}

	return nil
}

// dialer dials the port inside that `externalPort` reaches now.
func (p *Inbound) dialer(externalPort uint16) func() (net.Conn, error) {
	return func() (net.Conn, error) {
		p.mu.Lock()
		existing, ok := p.ports[externalPort]

		var internalPort uint16
		if ok {
			internalPort = existing.route.InternalPort
		}
		p.mu.Unlock()

		if !ok {
			return nil, net.ErrClosed
		}

		return p.namespace.Dial(internalPort)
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
