package forward

import (
	"fmt"
	"net"
	"net/netip"
	"slices"
	"strconv"
	"sync"
)

// Reverse is a port inside the namespace that reaches a port on the host, such as a container's
// port the Docker proxy carries in.
type Reverse struct {
	Port   uint16 `json:"port"`
	Target string `json:"target"`
	Owner  string `json:"owner"`

	listener net.Listener
}

// Reverses are a namespace's reverses, by port.
type Reverses struct {
	namespace Namespace
	mu        sync.Mutex
	reverses  map[uint16]*Reverse
}

// NewReverses returns the reverses of `namespace`.
func NewReverses(namespace Namespace) *Reverses {
	return &Reverses{namespace: namespace, reverses: map[uint16]*Reverse{}}
}

// Add listens on `port` on localhost inside the namespace, and carries each connection to `target`
// on the host, for `owner`. A port another owner reverses can't be taken.
func (r *Reverses) Add(port uint16, target netip.AddrPort, owner string) (Reverse, error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	if existing, ok := r.reverses[port]; ok {
		if existing.Owner == owner {
			return *existing, nil
		}

		return Reverse{}, fmt.Errorf("port %d is already reversed to %s", port, existing.Target)
	}

	listener, err := r.namespace.Listen(net.JoinHostPort("127.0.0.1", strconv.Itoa(int(port))))
	if err != nil {
		return Reverse{}, err
	}

	reverse := &Reverse{Port: port, Target: target.String(), Owner: owner, listener: listener}
	r.reverses[port] = reverse

	go serve(listener, func() (net.Conn, error) { return net.Dial("tcp", target.String()) })

	return *reverse, nil
}

// RemoveOwner closes every reverse of `owner`.
func (r *Reverses) RemoveOwner(owner string) {
	r.mu.Lock()
	defer r.mu.Unlock()

	for port, existing := range r.reverses {
		if existing.Owner == owner {
			existing.listener.Close()
			delete(r.reverses, port)
		}
	}
}

// List lists the reverses, by port.
func (r *Reverses) List() []Reverse {
	r.mu.Lock()
	defer r.mu.Unlock()

	reverses := make([]Reverse, 0, len(r.reverses))
	for _, reverse := range r.reverses {
		reverses = append(reverses, *reverse)
	}

	slices.SortFunc(reverses, func(a, b Reverse) int { return int(a.Port) - int(b.Port) })

	return reverses
}
