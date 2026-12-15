// Package tcpproxy carries TCP connections across the namespace's boundary: Inbound listens on host
// ports and connects to ports inside, and Outbound listens on ports inside and connects to the host.
package tcpproxy

import (
	"errors"
	"fmt"
	"log"
	"net"
	"strconv"
	"sync"

	"github.com/orianna-ai/network-namespace/internal/netstack"
)

// Namespace is what the proxies need from a running namespace.
type Namespace interface {
	Dial(port uint16) (net.Conn, error)
	Listen(address string) (net.Listener, error)
}

// Mapping carries a port on the host to a port on localhost inside the namespace.
type Mapping struct {
	// ExternalIP and ExternalPort are where it listens on the host: every address if ExternalIP is
	// empty, and a free port if ExternalPort is 0.
	ExternalIP   string
	ExternalPort uint16

	// InternalPort is the port inside.
	InternalPort uint16
}

// inboundPort is a host port that reaches a port inside the namespace.
type inboundPort struct {
	mapping  Mapping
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

// Set makes the proxied ports `mappings`, and returns them as they listen, in the same order. A port
// that stays keeps listening, with its connections; a mapping with no host port keeps the host port
// it had before for the same port inside. When a new one can't listen, nothing changes.
func (p *Inbound) Set(mappings []Mapping) ([]Mapping, error) {
	p.mu.Lock()
	defer p.mu.Unlock()

	listening := make([]Mapping, len(mappings))
	kept := map[uint16]bool{}
	retarget := map[uint16]uint16{}

	var added []int

	for i, mapping := range mappings {
		if mapping.ExternalIP == "" {
			mapping.ExternalIP = "0.0.0.0"
		}

		existing := p.match(mapping, kept)
		if existing == nil {
			listening[i] = mapping
			added = append(added, i)
			continue
		}

		kept[existing.mapping.ExternalPort] = true
		retarget[existing.mapping.ExternalPort] = mapping.InternalPort
		listening[i] = existing.mapping
		listening[i].InternalPort = mapping.InternalPort
	}

	// A mapping that moves an existing host port to another address must close it first.
	for _, i := range added {
		hostPort := listening[i].ExternalPort
		if existing, ok := p.ports[hostPort]; ok && hostPort != 0 && !kept[hostPort] {
			_ = existing.listener.Close()
			delete(p.ports, hostPort)
		}
	}

	var opened []*inboundPort

	for _, i := range added {
		mapping := listening[i]

		listener, err := net.Listen("tcp", net.JoinHostPort(mapping.ExternalIP, strconv.Itoa(int(mapping.ExternalPort))))
		if err != nil {
			for _, o := range opened {
				_ = o.listener.Close()
			}

			return nil, fmt.Errorf("route %s:%d -> %d: %w", mapping.ExternalIP, mapping.ExternalPort, mapping.InternalPort, err)
		}

		mapping.ExternalPort = uint16(listener.Addr().(*net.TCPAddr).Port)
		listening[i] = mapping
		opened = append(opened, &inboundPort{mapping: mapping, listener: listener})
	}

	for port, existing := range p.ports {
		if !kept[port] {
			_ = existing.listener.Close()
			delete(p.ports, port)
		} else {
			existing.mapping.InternalPort = retarget[port]
		}
	}

	for _, o := range opened {
		p.ports[o.mapping.ExternalPort] = o
		go serve(o.listener, p.dialer(o.mapping.ExternalPort))
	}

	return listening, nil
}

// match finds the existing port `mapping` describes that isn't already kept: the one on its host
// port and address, or with no host port, one on its address to the same port.
func (p *Inbound) match(mapping Mapping, kept map[uint16]bool) *inboundPort {
	if mapping.ExternalPort != 0 {
		if existing, ok := p.ports[mapping.ExternalPort]; ok && existing.mapping.ExternalIP == mapping.ExternalIP && !kept[mapping.ExternalPort] {
			return existing
		}

		return nil
	}

	for port, existing := range p.ports {
		if !kept[port] && existing.mapping.ExternalIP == mapping.ExternalIP && existing.mapping.InternalPort == mapping.InternalPort {
			return existing
		}
	}

	return nil
}

// dialer dials the port inside that `hostPort` reaches now.
func (p *Inbound) dialer(hostPort uint16) func() (net.Conn, error) {
	return func() (net.Conn, error) {
		p.mu.Lock()
		existing, ok := p.ports[hostPort]
		p.mu.Unlock()

		if !ok {
			return nil, net.ErrClosed
		}

		return p.namespace.Dial(existing.mapping.InternalPort)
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
				log.Printf("accept on %s: %v", listener.Addr(), err)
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
