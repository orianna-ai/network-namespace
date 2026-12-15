package forward

import (
	"log"
	"net/netip"
	"time"

	"github.com/orianna-ai/network-namespace/internal/procnet"
)

// Auto keeps every port the host listens on reachable at the same port inside the namespace. Each
// second it reverses the host's loopback and wildcard listeners, and drops the reverses of those
// that went away. A port the command already listens on stays the command's: reversing it fails,
// and is tried again later.
type Auto struct {
	// Exclude reports the host ports never to reverse, such as the namespace's own forwards.
	Exclude func() map[uint16]bool

	// Proc is the host's /proc/net directory.
	Proc string

	failed map[uint16]time.Time
	logged map[uint16]time.Time
}

// Run keeps `reverses` in step until `stop` is closed, starting with a pass of Sync.
func (a *Auto) Run(reverses *Reverses, stop <-chan struct{}) {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()

	for {
		a.Sync(reverses)

		select {
		case <-stop:
			return
		case <-ticker.C:
		}
	}
}

// Sync reverses the host ports listening now, and drops the reverses of those that went away.
func (a *Auto) Sync(reverses *Reverses) {
	if a.failed == nil {
		a.failed, a.logged = map[uint16]time.Time{}, map[uint16]time.Time{}
	}

	listening := a.listening()

	for port := range listening {
		if time.Since(a.failed[port]) < 10*time.Second {
			continue
		}

		if _, err := reverses.Add(port, netip.AddrPortFrom(loopback, port), OwnerAuto); err != nil {
			a.failed[port] = time.Now()

			if time.Since(a.logged[port]) > time.Minute {
				a.logged[port] = time.Now()
				log.Printf("reverse host port %d: %v", port, err)
			}
		}
	}

	for port := range reverses.Owned(OwnerAuto) {
		if !listening[port] {
			_ = reverses.Remove(port, OwnerAuto)
		}
	}
}

var loopback = netip.AddrFrom4([4]byte{127, 0, 0, 1})

// listening lists the host's ports listening on 127.0.0.1, ::1 or a wildcard address. Other
// loopback addresses, like a namespace's own address for its containers, belong to someone else.
func (a *Auto) listening() map[uint16]bool {
	listeners, err := procnet.Listeners(a.Proc)
	if err != nil {
		log.Printf("reverse-all: %v", err)

		return nil
	}

	excluded := map[uint16]bool{}
	if a.Exclude != nil {
		excluded = a.Exclude()
	}

	ports := map[uint16]bool{}

	for _, l := range listeners {
		if !l.Address.IsUnspecified() && l.Address != loopback && l.Address != netip.IPv6Loopback() {
			continue
		}

		if !excluded[l.Port] {
			ports[l.Port] = true
		}
	}

	return ports
}
