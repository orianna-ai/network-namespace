// Package forward connects ports across the namespace's boundary: publications carry a port on
// the host into the namespace, and inward forwards carry a port inside the namespace out to the
// host.
package forward

import (
	"errors"
	"fmt"
	"log"
	"net"
	"net/netip"
	"slices"
	"strconv"
	"sync"

	"github.com/orianna-ai/network-namespace/internal/netstack"
)

// Namespace is what forwards need from a running namespace.
type Namespace interface {
	Dial(port uint16) (net.Conn, error)
	Listen(address string) (net.Listener, error)
}

// Publication is a port on the host that reaches a port inside the namespace.
type Publication struct {
	HostAddress string `json:"host_address"`
	HostPort    uint16 `json:"host_port"`
	Port        uint16 `json:"port"`

	listener net.Listener
}

// Publisher keeps a namespace's publications.
type Publisher struct {
	namespace    Namespace
	mu           sync.Mutex
	publications map[uint16]*Publication
}

// NewPublisher returns a publisher for namespace.
func NewPublisher(namespace Namespace) *Publisher {
	return &Publisher{namespace: namespace, publications: map[uint16]*Publication{}}
}

// Publish listens on hostAddress:hostPort, a free port if hostPort is 0, and carries each
// connection to localhost:port inside the namespace.
func (p *Publisher) Publish(hostAddress string, hostPort, port uint16) (Publication, error) {
	if hostAddress == "" {
		hostAddress = "0.0.0.0"
	}
	listener, err := net.Listen("tcp", net.JoinHostPort(hostAddress, strconv.Itoa(int(hostPort))))
	if err != nil {
		return Publication{}, err
	}
	hostPort = uint16(listener.Addr().(*net.TCPAddr).Port)

	publication := &Publication{HostAddress: hostAddress, HostPort: hostPort, Port: port, listener: listener}
	p.mu.Lock()
	p.publications[hostPort] = publication
	p.mu.Unlock()

	go func() {
		for {
			client, err := listener.Accept()
			if err != nil {
				return
			}
			go func() {
				defer client.Close()
				inside, err := p.namespace.Dial(port)
				if err != nil {
					return
				}
				defer inside.Close()
				netstack.Pipe(client, inside)
			}()
		}
	}()
	return *publication, nil
}

// Unpublish closes the publication on hostPort.
func (p *Publisher) Unpublish(hostPort uint16) error {
	p.mu.Lock()
	defer p.mu.Unlock()

	publication, ok := p.publications[hostPort]
	if !ok {
		return fmt.Errorf("nothing is published on host port %d", hostPort)
	}
	delete(p.publications, hostPort)
	return publication.listener.Close()
}

// Publications lists the publications, by host port.
func (p *Publisher) Publications() []Publication {
	p.mu.Lock()
	defer p.mu.Unlock()

	var publications []Publication
	for _, publication := range p.publications {
		publications = append(publications, *publication)
	}
	slices.SortFunc(publications, func(a, b Publication) int { return int(a.HostPort) - int(b.HostPort) })
	return publications
}

// HostPorts are the host ports in use, which mirroring must not carry back into the namespace.
func (p *Publisher) HostPorts() map[uint16]bool {
	p.mu.Lock()
	defer p.mu.Unlock()

	ports := map[uint16]bool{}
	for port := range p.publications {
		ports[port] = true
	}
	return ports
}

// Inward is a port inside the namespace that reaches a port on the host.
type Inward struct {
	Port   uint16 `json:"port"`
	Target string `json:"target"`
	Owner  string `json:"owner"`

	listener net.Listener
}

// Inwards keeps a namespace's inward forwards. Each has an owner (a mirror, a container), and an
// owner can take a port over from a mirror.
type Inwards struct {
	namespace Namespace
	mu        sync.Mutex
	forwards  map[uint16]*Inward
}

// MirrorOwner owns the forwards of mirrored host ports, which any other owner takes over.
const MirrorOwner = "mirror"

// NewInwards returns the inward forwards of namespace.
func NewInwards(namespace Namespace) *Inwards {
	return &Inwards{namespace: namespace, forwards: map[uint16]*Inward{}}
}

// Forward listens on 127.0.0.1:port inside the namespace and carries each connection to target
// on the host.
func (f *Inwards) Forward(port uint16, target netip.AddrPort, owner string) error {
	f.mu.Lock()
	defer f.mu.Unlock()

	if existing, ok := f.forwards[port]; ok {
		if existing.Owner == owner || owner == MirrorOwner {
			return nil
		}
		existing.listener.Close()
		delete(f.forwards, port)
	}

	listener, err := f.namespace.Listen(net.JoinHostPort("127.0.0.1", strconv.Itoa(int(port))))
	if err != nil {
		return err
	}
	forward := &Inward{Port: port, Target: target.String(), Owner: owner, listener: listener}
	f.forwards[port] = forward

	go func() {
		for {
			client, err := listener.Accept()
			if err != nil {
				if !errors.Is(err, net.ErrClosed) {
					log.Printf("forward port %d: %v", port, err)
				}
				return
			}
			go func() {
				defer client.Close()
				upstream, err := net.Dial("tcp", target.String())
				if err != nil {
					return
				}
				defer upstream.Close()
				netstack.Pipe(client, upstream)
			}()
		}
	}()
	return nil
}

// Close closes owner's forward of port.
func (f *Inwards) Close(port uint16, owner string) {
	f.mu.Lock()
	defer f.mu.Unlock()

	if existing, ok := f.forwards[port]; ok && existing.Owner == owner {
		existing.listener.Close()
		delete(f.forwards, port)
	}
}

// CloseOwner closes every forward of owner.
func (f *Inwards) CloseOwner(owner string) {
	f.mu.Lock()
	defer f.mu.Unlock()

	for port, existing := range f.forwards {
		if existing.Owner == owner {
			existing.listener.Close()
			delete(f.forwards, port)
		}
	}
}

// Owned lists the ports owner forwards.
func (f *Inwards) Owned(owner string) map[uint16]bool {
	f.mu.Lock()
	defer f.mu.Unlock()

	ports := map[uint16]bool{}
	for port, existing := range f.forwards {
		if existing.Owner == owner {
			ports[port] = true
		}
	}
	return ports
}

// Forwards lists the inward forwards, by port.
func (f *Inwards) Forwards() []Inward {
	f.mu.Lock()
	defer f.mu.Unlock()

	var forwards []Inward
	for _, forward := range f.forwards {
		forwards = append(forwards, *forward)
	}
	slices.SortFunc(forwards, func(a, b Inward) int { return int(a.Port) - int(b.Port) })
	return forwards
}
