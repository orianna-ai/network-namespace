// Package portforward carries connections across the namespace's boundary: forwards carry a port on
// the host to a port inside the namespace, and reverses carry a port inside to a port on the host.
package portforward

import (
	"errors"
	"fmt"
	"log"
	"net"
	"slices"
	"strconv"
	"sync"

	"github.com/orianna-ai/network-namespace/internal/api"
	"github.com/orianna-ai/network-namespace/internal/netstack"
)

// Namespace is what forwards and reverses need from a running namespace.
type Namespace interface {
	Dial(port uint16) (net.Conn, error)
	Listen(address string) (net.Listener, error)
}

// forward is a host port that reaches a port inside the namespace.
type forward struct {
	rule     api.IngressRule
	listener net.Listener
}

// Forwarder carries a namespace's ingress: host ports that reach ports inside.
type Forwarder struct {
	namespace Namespace
	mu        sync.Mutex
	forwards  map[uint16]*forward
}

// NewForwarder returns a forwarder for `namespace`.
func NewForwarder(namespace Namespace) *Forwarder {
	return &Forwarder{namespace: namespace, forwards: map[uint16]*forward{}}
}

// Set makes the forwards `rules`. A forward that stays keeps listening, with its connections; a
// rule with no host port keeps the one an existing forward to the same port was given. When a new
// one can't listen, nothing changes.
func (f *Forwarder) Set(rules []api.IngressRule) error {
	f.mu.Lock()
	defer f.mu.Unlock()

	kept := map[uint16]bool{}
	retarget := map[uint16]uint16{}

	var added []api.IngressRule

	for _, rule := range rules {
		if rule.HostAddress == "" {
			rule.HostAddress = "0.0.0.0"
		}

		existing := f.match(rule, kept)
		if existing == nil {
			added = append(added, rule)
			continue
		}

		kept[existing.rule.HostPort] = true
		retarget[existing.rule.HostPort] = rule.Port
	}

	// A rule that moves an existing host port to another address must close it first.
	for _, rule := range added {
		if existing, ok := f.forwards[rule.HostPort]; ok && rule.HostPort != 0 && !kept[rule.HostPort] {
			_ = existing.listener.Close()
			delete(f.forwards, rule.HostPort)
		}
	}

	var opened []*forward

	for _, rule := range added {
		listener, err := net.Listen("tcp", net.JoinHostPort(rule.HostAddress, strconv.Itoa(int(rule.HostPort))))
		if err != nil {
			for _, o := range opened {
				_ = o.listener.Close()
			}

			return fmt.Errorf("ingress %s:%d -> %d: %w", rule.HostAddress, rule.HostPort, rule.Port, err)
		}

		rule.HostPort = uint16(listener.Addr().(*net.TCPAddr).Port)
		opened = append(opened, &forward{rule: rule, listener: listener})
	}

	for port, existing := range f.forwards {
		if !kept[port] {
			_ = existing.listener.Close()
			delete(f.forwards, port)
		} else {
			existing.rule.Port = retarget[port]
		}
	}

	for _, o := range opened {
		f.forwards[o.rule.HostPort] = o
		go serve(o.listener, f.dialer(o.rule.HostPort))
	}

	return nil
}

// match finds the existing forward `rule` describes that isn't already kept: the one on its host
// port and address, or with no host port, one on its address to the same port.
func (f *Forwarder) match(rule api.IngressRule, kept map[uint16]bool) *forward {
	if rule.HostPort != 0 {
		if existing, ok := f.forwards[rule.HostPort]; ok && existing.rule.HostAddress == rule.HostAddress && !kept[rule.HostPort] {
			return existing
		}

		return nil
	}

	for port, existing := range f.forwards {
		if !kept[port] && existing.rule.HostAddress == rule.HostAddress && existing.rule.Port == rule.Port {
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

		return f.namespace.Dial(existing.rule.Port)
	}
}

// List lists the forwards' rules, with the host ports they listen on, by host port.
func (f *Forwarder) List() []api.IngressRule {
	f.mu.Lock()
	defer f.mu.Unlock()

	rules := make([]api.IngressRule, 0, len(f.forwards))
	for _, existing := range f.forwards {
		rules = append(rules, existing.rule)
	}

	slices.SortFunc(rules, func(a, b api.IngressRule) int { return int(a.HostPort) - int(b.HostPort) })

	return rules
}

// Close closes every forward.
func (f *Forwarder) Close() {
	_ = f.Set(nil)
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
