//go:build linux || darwin

package tcpproxy

import (
	"cmp"
	"fmt"
	"net"
	"net/netip"
	"slices"
	"strconv"
	"sync"
)

// OutboundPort is a port inside the namespace that reaches a port on the host, such as a
// container's port the Docker proxy carries in.
type OutboundPort struct {
	// Port is the port inside the namespace.
	Port uint16

	// Target is the address on the host that the port reaches.
	Target string

	// Owner is who added the port: the ID of the container it forwards.
	Owner string

	// port listens on the port inside, and holds the connections open through it.
	port *port
}

// Outbound carries ports inside a namespace to ports on the host.
type Outbound struct {
	// network is the network inside the namespace, which the ports are in.
	network Network

	// mu guards ports.
	mu sync.Mutex

	// ports are the ports listening inside, by port.
	ports map[uint16]*OutboundPort
}

// NewOutbound returns an outbound proxy out of `network`.
func NewOutbound(network Network) *Outbound {
	return &Outbound{network: network, ports: map[uint16]*OutboundPort{}}
}

// Add listens on `port` on localhost inside the namespace, and carries each connection to `target`
// on the host, for `owner`. A port another owner has can't be taken.
func (p *Outbound) Add(port uint16, target netip.AddrPort, owner string) (OutboundPort, error) {
	p.mu.Lock()
	defer p.mu.Unlock()

	if existing, ok := p.ports[port]; ok {
		if existing.Owner == owner {
			return *existing, nil
		}

		return OutboundPort{}, fmt.Errorf("port %d already reaches %s", port, existing.Target)
	}

	listener, err := p.network.Listen(net.JoinHostPort("127.0.0.1", strconv.Itoa(int(port))))
	if err != nil {
		return OutboundPort{}, err
	}

	proxied := &OutboundPort{
		Port:   port,
		Target: target.String(),
		Owner:  owner,
		port:   newPort(listener),
	}
	p.ports[port] = proxied

	dial := func() (net.Conn, error) { return net.Dial("tcp", target.String()) }

	go serve(listener, proxied.port.handler(dial))

	return *proxied, nil
}

// RemoveOwner closes every port of `owner`, with its connections.
func (p *Outbound) RemoveOwner(owner string) {
	p.mu.Lock()
	defer p.mu.Unlock()

	for port, existing := range p.ports {
		if existing.Owner == owner {
			existing.port.close()
			delete(p.ports, port)
		}
	}
}

// RemoveAll closes every port, with its connections. Ports can be added again afterwards.
func (p *Outbound) RemoveAll() {
	p.mu.Lock()
	defer p.mu.Unlock()

	for port, existing := range p.ports {
		existing.port.close()
		delete(p.ports, port)
	}
}

// List lists the ports, by port number.
func (p *Outbound) List() []OutboundPort {
	p.mu.Lock()
	defer p.mu.Unlock()

	ports := make([]OutboundPort, 0, len(p.ports))
	for _, port := range p.ports {
		ports = append(ports, *port)
	}

	slices.SortFunc(ports, func(a, b OutboundPort) int { return cmp.Compare(a.Port, b.Port) })

	return ports
}
