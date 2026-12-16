//go:build linux

package daemon

import (
	"log/slog"
	"maps"
	"net"
	"net/netip"
	"slices"
	"time"

	"github.com/orianna-ai/network-namespace/internal/api"
	"github.com/orianna-ai/network-namespace/internal/dnsfilter"
	"github.com/orianna-ai/network-namespace/internal/sockdiag"
)

// dial opens a connection a command inside opened out of the namespace, as the firewall allows.
// A TCP connection to the localhost fallback comes here when the helper hadn't seen anything
// listen on its port inside; if something has started to since, the connection goes to it,
// whatever the routes to the host allow, as it never leaves the namespace.
func (d *Daemon) dial(network string, destination netip.AddrPort) (net.Conn, error) {
	if network == "tcp" && destination.Addr() == d.localhost &&
		d.listeningInside(destination.Port()) {
		return d.ns.Dial(destination.Port())
	}

	target, err := d.policy.Load().Target(destination)
	if err != nil {
		d.logRefused(destination, err)
		return nil, err
	}

	return net.DialTimeout(network, target.String(), 10*time.Second)
}

// logRefused logs a refused connection, once a minute for each destination. It forgets
// destinations last refused over a minute ago, so what it remembers stays bounded.
func (d *Daemon) logRefused(destination netip.AddrPort, err error) {
	d.deniedMu.Lock()
	defer d.deniedMu.Unlock()

	if last, ok := d.denied[destination]; ok && time.Since(last) <= time.Minute {
		return
	}

	if d.denied == nil {
		d.denied = map[netip.AddrPort]time.Time{}
	}

	maps.DeleteFunc(d.denied, func(_ netip.AddrPort, last time.Time) bool {
		return time.Since(last) > time.Minute
	})

	d.denied[destination] = time.Now()
	slog.Warn("refused a connection", "destination", destination, "err", err)
}

// listeningInside reports whether something listens on `port` at 127.0.0.1 or a wildcard address
// inside the namespace.
func (d *Daemon) listeningInside(port uint16) bool {
	listeners, err := d.ns.Listeners()
	if err != nil {
		return false
	}

	return slices.ContainsFunc(listeners, func(l sockdiag.Listener) bool {
		return l.Port == port &&
			(l.Address.IsUnspecified() || l.Address == api.Localhost)
	})
}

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
