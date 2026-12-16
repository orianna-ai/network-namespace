//go:build linux

package daemon

import (
	"net/netip"

	"github.com/orianna-ai/network-namespace/internal/dnsfilter"
)

// dnsPort is the port DNS queries go to.
const dnsPort = 53

// answer answers a DNS query a command inside sends to port 53 about a name a route to the
// internet blocks, with NXDOMAIN, so that it never leaves the namespace. It's nil for any other
// datagram.
func (d *Daemon) answer(destination netip.AddrPort, datagram []byte) []byte {
	if destination.Port() != dnsPort {
		return nil
	}

	domains := d.policy.Load().BlockedDomains()
	if len(domains) == 0 {
		return nil
	}

	return dnsfilter.Reply(datagram, domains)
}
