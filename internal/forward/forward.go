// Package forward carries connections across the namespace's boundary: forwards carry a port on
// the host to a port inside the namespace, and reverses carry a port inside to a port on the host.
package forward

import (
	"errors"
	"fmt"
	"log"
	"net"
	"slices"
	"strconv"
	"sync"

	"github.com/orianna-ai/network-namespace/internal/netstack"
)

// Namespace is what forwards and reverses need from a running namespace.
type Namespace interface {
	Dial(port uint16) (net.Conn, error)
	Listen(address string) (net.Listener, error)
}

// Forward is a port on the host that reaches a port inside the namespace.
type Forward struct {
	HostAddress string `json:"host_address"`
	HostPort    uint16 `json:"host_port"`
	Port        uint16 `json:"port"`

	listener net.Listener
}

// Forwards are a namespace's forwards, by host port.
type Forwards struct {
	namespace Namespace
	mu        sync.Mutex
	forwards  map[uint16]*Forward
}

// NewForwards returns the forwards of `namespace`.
func NewForwards(namespace Namespace) *Forwards {
	return &Forwards{namespace: namespace, forwards: map[uint16]*Forward{}}
}

// Add listens on `hostAddress`:`hostPort`, a free port if `hostPort` is 0, and carries each
// connection to `port` on localhost inside the namespace.
func (f *Forwards) Add(hostAddress string, hostPort uint16, port uint16) (Forward, error) {
	if hostAddress == "" {
		hostAddress = "0.0.0.0"
	}

	listener, err := net.Listen("tcp", net.JoinHostPort(hostAddress, strconv.Itoa(int(hostPort))))
	if err != nil {
		return Forward{}, err
	}

	forward := &Forward{
		HostAddress: hostAddress,
		HostPort:    uint16(listener.Addr().(*net.TCPAddr).Port),
		Port:        port,
		listener:    listener,
	}

	f.mu.Lock()
	f.forwards[forward.HostPort] = forward
	f.mu.Unlock()

	go serve(listener, func() (net.Conn, error) { return f.namespace.Dial(port) })

	return *forward, nil
}

// Remove closes the forward on `hostPort`.
func (f *Forwards) Remove(hostPort uint16) error {
	f.mu.Lock()
	defer f.mu.Unlock()

	forward, ok := f.forwards[hostPort]
	if !ok {
		return fmt.Errorf("nothing is forwarded from host port %d", hostPort)
	}

	delete(f.forwards, hostPort)

	return forward.listener.Close()
}

// List lists the forwards, by host port.
func (f *Forwards) List() []Forward {
	f.mu.Lock()
	defer f.mu.Unlock()

	forwards := make([]Forward, 0, len(f.forwards))
	for _, forward := range f.forwards {
		forwards = append(forwards, *forward)
	}

	slices.SortFunc(forwards, func(a, b Forward) int { return int(a.HostPort) - int(b.HostPort) })

	return forwards
}

// HostPorts are the host ports the forwards listen on.
func (f *Forwards) HostPorts() map[uint16]bool {
	f.mu.Lock()
	defer f.mu.Unlock()

	ports := map[uint16]bool{}
	for port := range f.forwards {
		ports[port] = true
	}

	return ports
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
