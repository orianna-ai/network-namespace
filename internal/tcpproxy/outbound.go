//go:build linux

package tcpproxy

import (
	"fmt"
	"net"
	"net/netip"
	"slices"
	"strconv"
	"sync"
)

// outboundPort is a port inside the namespace that reaches a port on the host, such as a
// container's port the Docker proxy carries in.
type outboundPort struct {
	// target is the address on the host that the port reaches.
	target netip.AddrPort

	// owner is who added the port: the ID of the container it forwards.
	owner string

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
	ports map[uint16]*outboundPort
}

// NewOutbound returns an outbound proxy out of `network`.
func NewOutbound(network Network) *Outbound {
	return &Outbound{network: network, ports: map[uint16]*outboundPort{}}
}

// Add listens on `port` on localhost inside the namespace, and carries each connection to `target`
// on the host, for `owner`. Adding a port its owner has already does nothing, and a port another
// owner has can't be taken.
func (p *Outbound) Add(port uint16, target netip.AddrPort, owner string) error {
	p.mu.Lock()
	defer p.mu.Unlock()

	if existing, ok := p.ports[port]; ok {
		if existing.owner == owner {
			return nil
		}

		return fmt.Errorf("port %d already reaches %s", port, existing.target)
	}

	listener, err := p.network.Listen(net.JoinHostPort("127.0.0.1", strconv.Itoa(int(port))))
	if err != nil {
		return err
	}

	proxied := &outboundPort{target: target, owner: owner, port: newPort(listener)}
	p.ports[port] = proxied

	dial := func() (net.Conn, error) { return net.Dial("tcp", target.String()) }

	go serve(listener, proxied.port.handler(dial))

	return nil
}

// RemoveOwner closes every port of `owner`, with its connections.
func (p *Outbound) RemoveOwner(owner string) {
	p.mu.Lock()
	defer p.mu.Unlock()

	for port, existing := range p.ports {
		if existing.owner == owner {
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

// Owners lists the owners of the ports, each once, in order.
func (p *Outbound) Owners() []string {
	p.mu.Lock()
	defer p.mu.Unlock()

	owners := make([]string, 0, len(p.ports))
	for _, existing := range p.ports {
		owners = append(owners, existing.owner)
	}

	slices.Sort(owners)

	return slices.Compact(owners)
}
