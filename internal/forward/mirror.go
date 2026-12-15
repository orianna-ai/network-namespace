package forward

import (
	"log"
	"net/netip"
	"time"

	"github.com/orianna-ai/network-namespace/internal/procnet"
)

// Mirror keeps the host's listening ports reachable at the same ports inside the namespace. Each
// second it forwards the host's loopback and wildcard listeners that match, and drops the forwards
// of those that went away. A boot that already listens on a port keeps it: the mirror's listen
// fails and it tries again later.
type Mirror struct {
	// Ports to mirror; every host port when All.
	Ports map[uint16]bool
	All   bool

	// Exclude reports the host ports never to mirror, such as this namespace's own publications.
	Exclude func() map[uint16]bool

	// Proc is the host's /proc/net directory.
	Proc string

	failed, logged map[uint16]time.Time
}

// Run mirrors into inwards until stop is closed, starting with a pass of Sync.
func (m *Mirror) Run(inwards *Inwards, stop <-chan struct{}) {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()

	for {
		m.Sync(inwards)
		select {
		case <-stop:
			return
		case <-ticker.C:
		}
	}
}

// Sync forwards the host ports listening now, and drops the forwards of those that went away.
func (m *Mirror) Sync(inwards *Inwards) {
	if m.failed == nil {
		m.failed, m.logged = map[uint16]time.Time{}, map[uint16]time.Time{}
	}

	listening := m.listening()
	for port := range listening {
		if time.Since(m.failed[port]) < 10*time.Second {
			continue
		}
		if err := inwards.Forward(port, netip.AddrPortFrom(loopback, port), MirrorOwner); err != nil {
			m.failed[port] = time.Now()
			if time.Since(m.logged[port]) > time.Minute {
				m.logged[port] = time.Now()
				log.Printf("mirror host port %d: %v", port, err)
			}
		}
	}
	for port := range inwards.Owned(MirrorOwner) {
		if !listening[port] {
			inwards.Close(port, MirrorOwner)
		}
	}
}

var loopback = netip.AddrFrom4([4]byte{127, 0, 0, 1})

func (m *Mirror) listening() map[uint16]bool {
	listeners, err := procnet.Listeners(m.Proc)
	if err != nil {
		log.Printf("mirror: %v", err)
		return nil
	}

	excluded := map[uint16]bool{}
	if m.Exclude != nil {
		excluded = m.Exclude()
	}

	ports := map[uint16]bool{}
	for _, l := range listeners {
		// Only 127.0.0.1, ::1 and wildcards: other loopback addresses, like a namespace's own
		// address for its containers, belong to someone else.
		if !l.Address.IsUnspecified() && l.Address != loopback && l.Address != netip.IPv6Loopback() {
			continue
		}
		if excluded[l.Port] || (!m.All && !m.Ports[l.Port]) {
			continue
		}
		ports[l.Port] = true
	}
	return ports
}
