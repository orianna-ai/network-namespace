// Package portforward carries connections across the namespace's boundary: forwards carry a port on
// the host to a port inside the namespace, and reverses carry a port inside to a port on the host.
package portforward

import (
	"errors"
	"fmt"
	"log"
	"net"
	"strconv"
	"sync"

	"github.com/orianna-ai/network-namespace/internal/netstack"
)

// Namespace is what forwards and reverses need from a running namespace.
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

// forward is a host port that reaches a port inside the namespace.
type forward struct {
	mapping  Mapping
	listener net.Listener
}

// Forwarder carries a namespace's from_host routes: host ports that reach ports inside.
type Forwarder struct {
	namespace Namespace
	mu        sync.Mutex
	forwards  map[uint16]*forward
}

// NewForwarder returns a forwarder for `namespace`.
func NewForwarder(namespace Namespace) *Forwarder {
	return &Forwarder{namespace: namespace, forwards: map[uint16]*forward{}}
}

// Set makes the forwards `mappings`, and returns them as they listen, in the same order. A forward
// that stays keeps listening, with its connections; a mapping with no host port keeps the one an
// existing forward to the same port was given. When a new one can't listen, nothing changes.
func (f *Forwarder) Set(mappings []Mapping) ([]Mapping, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	listening := make([]Mapping, len(mappings))
	kept := map[uint16]bool{}
	retarget := map[uint16]uint16{}

	var added []int

	for i, mapping := range mappings {
		if mapping.ExternalIP == "" {
			mapping.ExternalIP = "0.0.0.0"
		}

		existing := f.match(mapping, kept)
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
		if existing, ok := f.forwards[hostPort]; ok && hostPort != 0 && !kept[hostPort] {
			_ = existing.listener.Close()
			delete(f.forwards, hostPort)
		}
	}

	var opened []*forward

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
		opened = append(opened, &forward{mapping: mapping, listener: listener})
	}

	for port, existing := range f.forwards {
		if !kept[port] {
			_ = existing.listener.Close()
			delete(f.forwards, port)
		} else {
			existing.mapping.InternalPort = retarget[port]
		}
	}

	for _, o := range opened {
		f.forwards[o.mapping.ExternalPort] = o
		go serve(o.listener, f.dialer(o.mapping.ExternalPort))
	}

	return listening, nil
}

// match finds the existing forward `mapping` describes that isn't already kept: the one on its host
// port and address, or with no host port, one on its address to the same port.
func (f *Forwarder) match(mapping Mapping, kept map[uint16]bool) *forward {
	if mapping.ExternalPort != 0 {
		if existing, ok := f.forwards[mapping.ExternalPort]; ok && existing.mapping.ExternalIP == mapping.ExternalIP && !kept[mapping.ExternalPort] {
			return existing
		}

		return nil
	}

	for port, existing := range f.forwards {
		if !kept[port] && existing.mapping.ExternalIP == mapping.ExternalIP && existing.mapping.InternalPort == mapping.InternalPort {
			return existing
		}
	}

	return nil
}

// dialer dials the port inside that the forward on `hostPort` reaches now.
func (f *Forwarder) dialer(hostPort uint16) func() (net.Conn, error) {
	return func() (net.Conn, error) {
		f.mu.Lock()
		existing, ok := f.forwards[hostPort]
		f.mu.Unlock()

		if !ok {
			return nil, net.ErrClosed
		}

		return f.namespace.Dial(existing.mapping.InternalPort)
	}
}

// Close closes every forward.
func (f *Forwarder) Close() {
	_, _ = f.Set(nil)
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
