//go:build linux

package daemon

import (
	"net/netip"

	"github.com/orianna-ai/network-namespace/internal/dnsfilter"
)

// answer answers a DNS query a command inside sends to port 53 about a name a route to the
// internet blocks, with NXDOMAIN, so that it never leaves the namespace. It's nil for any other
// datagram.
func (d *Daemon) answer(destination netip.AddrPort, datagram []byte) []byte {
	if destination.Port() != dnsfilter.Port {
		return nil
	}

	domains := d.policy.Load().BlockedDomains()
	if len(domains) == 0 {
		return nil
	}

	return dnsfilter.Reply(datagram, domains)
}
