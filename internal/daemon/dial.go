package daemon

import (
	"log/slog"
	"net"
	"net/netip"
	"slices"
	"time"

	"github.com/orianna-ai/network-namespace/internal/api"
	"github.com/orianna-ai/network-namespace/internal/sockdiag"
)

// dial opens a connection a command inside opened out of the namespace, as the firewall allows.
// A TCP connection to the localhost fallback comes here when the helper hadn't seen anything
// listen on its port inside; if something has started to since, the connection goes to it.
func (d *Daemon) dial(network string, destination netip.AddrPort) (net.Conn, error) {
	policy := d.policy.Load()

	target, err := policy.Target(destination)
	if err != nil {
		d.logRefused(destination, err)
		return nil, err
	}

	if network == "tcp" && destination.Addr() == d.localhost &&
		d.listeningInside(destination.Port()) {
		return d.ns.Dial(destination.Port())
	}

	return net.DialTimeout(network, target.String(), 10*time.Second)
}

// logRefused logs a refused connection, once a minute for each destination. It forgets
// destinations last refused over a minute ago, so what it remembers stays bounded.
func (d *Daemon) logRefused(destination netip.AddrPort, err error) {
	last, _ := d.denied.Load(destination)
	if last, ok := last.(time.Time); ok && time.Since(last) <= time.Minute {
		return
	}

	d.denied.Range(func(key, value any) bool {
		if time.Since(value.(time.Time)) > time.Minute {
			d.denied.Delete(key)
		}

		return true
	})

	d.denied.Store(destination, time.Now())
	slog.Warn("refused a connection", "destination", destination, "err", err)
}

// listeningInside reports whether something listens on `port` at 127.0.0.1 or a wildcard address
// inside the namespace.
func (d *Daemon) listeningInside(port uint16) bool {
	listeners, err := d.ns.Listeners()
	if err != nil {
		return false
	}

	return slices.ContainsFunc(listeners, func(l sockdiag.Socket) bool {
		return l.Port == port &&
			(l.Address.IsUnspecified() || l.Address == api.Localhost)
	})
}
