//go:build linux

package daemon

import (
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"os"

	"github.com/gofrs/flock"

	"github.com/orianna-ai/network-namespace/internal/api"
	"github.com/orianna-ai/network-namespace/internal/dockerproxy"
	"github.com/orianna-ai/network-namespace/internal/paths"
)

// setDocker serves the Docker API inside as `route` says, or stops serving it if `route` is nil. A
// proxy that stays the same keeps serving. A proxy that replaces another keeps its forwards, so the
// ports of running containers stay forwarded across a change, or a failed update's rollback. A
// route's external IP is locked while the namespace uses it, so another namespace can't, and stays
// locked once the route is removed, until removeDocker has removed its containers. A route that
// names none keeps the one the namespace holds, or gets a free one.
func (d *Daemon) setDocker(route *api.ToDocker) error {
	if route != nil && d.docker != nil && sameDocker(*route, d.dockerRoute) {
		return nil
	}

	if route == nil {
		d.closeDocker()
		d.outbound.RemoveAll()

		return nil
	}

	held, err := d.lockExternalIP(route)
	if err != nil {
		return err
	}

	proxy, err := dockerproxy.New(d.name, held.ip, route.DockerHost, d.outbound)
	if err != nil {
		d.releaseIfNew(held)
		return err
	}

	d.closeDocker()

	listener, err := d.ns.Listen(fmt.Sprintf("127.0.0.1:%d", route.InternalPort))
	if err != nil {
		d.releaseIfNew(held)
		return fmt.Errorf("listen for Docker inside: %w", err)
	}

	d.setIPLock(held)

	running := *route
	running.ExternalIP = held.ip.String()

	d.docker = proxy
	d.docker.Start(listener)
	d.dockerRoute = running

	return nil
}

// releaseIfNew releases `held`, unless it's the IP the namespace holds.
func (d *Daemon) releaseIfNew(held *heldIP) {
	if held != d.heldIP {
		_ = held.lock.Close()
	}
}

// removeDocker removes the namespace's containers, volumes and networks from the Docker daemon of
// `before`, the route to Docker it had, once a change has removed that route or moved it to
// another daemon. Without a route to Docker, it then releases the external IP, which those
// containers published on until now.
func (d *Daemon) removeDocker(before, after *api.ToDocker) {
	if before == nil || (after != nil && after.DockerHost == before.DockerHost) {
		return
	}

	proxy, err := dockerproxy.New(d.name, netip.Addr{}, before.DockerHost, d.outbound)
	if err != nil {
		slog.Error("remove the namespace's Docker objects", "err", err)
	} else {
		proxy.Remove()
	}

	if after == nil {
		d.setIPLock(nil)
	}
}

// closeDocker stops serving the Docker API inside, if it's served.
func (d *Daemon) closeDocker() {
	if d.docker != nil {
		d.docker.Close()
		d.docker, d.dockerRoute = nil, api.ToDocker{}
	}
}

// sameDocker reports whether `route` is the route to Docker `running` runs: the same, or the same
// but for the external IP `running` picked.
func sameDocker(route, running api.ToDocker) bool {
	if route.ExternalIP == "" {
		route.ExternalIP = running.ExternalIP
	}

	return route == running
}

// firstPickedIP and lastPickedIP bound the external IPs a route to Docker that names none picks
// from.
var (
	firstPickedIP = netip.MustParseAddr("127.0.0.2")
	lastPickedIP  = netip.MustParseAddr("127.0.255.254")
)

// heldIP is an external IP the namespace holds, with the lock that reserves it.
type heldIP struct {
	// lock reserves ip for the namespace.
	lock *flock.Flock

	// ip is the external IP.
	ip netip.Addr
}

// lockExternalIP reserves `route`'s external IP for this namespace, unless it holds it already,
// and returns it with the lock to hold while `route` is the route to Docker. A route that names
// no IP keeps the one the namespace holds, or gets the first free one. Docker, not the daemon,
// binds the ports containers publish on the external IP, so two namespaces sharing one would never
// see a bind fail.
func (d *Daemon) lockExternalIP(route *api.ToDocker) (*heldIP, error) {
	if route.ExternalIP != "" {
		ip := netip.MustParseAddr(route.ExternalIP)

		held, err := d.tryLockIP(ip)
		if errors.Is(err, errIPTaken) {
			err = fmt.Errorf(
				"docker external_ip %s is another namespace's: give each namespace its own",
				ip,
			)
		}

		return held, err
	}

	if d.heldIP != nil {
		return d.heldIP, nil
	}

	for ip := firstPickedIP; ip.Compare(lastPickedIP) <= 0; ip = ip.Next() {
		held, err := d.tryLockIP(ip)
		if err == nil {
			return held, nil
		}

		if !errors.Is(err, errIPTaken) {
			return nil, err
		}
	}

	return nil, fmt.Errorf("no free docker external_ip from %s to %s",
		firstPickedIP, lastPickedIP)
}

// errIPTaken is returned when another namespace holds an external IP.
var errIPTaken = errors.New("another namespace holds the IP")

// tryLockIP locks `ip` for this namespace, unless it holds it already, and returns it with the
// lock, or errIPTaken if another namespace holds it.
func (d *Daemon) tryLockIP(ip netip.Addr) (*heldIP, error) {
	if d.heldIP != nil && d.heldIP.ip == ip {
		return d.heldIP, nil
	}

	if err := os.MkdirAll(paths.IPDir(d.root, ip.String()), 0o700); err != nil {
		return nil, err
	}

	lock := flock.New(paths.IPLockFile(d.root, ip.String()))

	locked, err := lock.TryLock()
	if err != nil {
		_ = lock.Close()
		return nil, fmt.Errorf("lock %s: %w", ip, err)
	}

	if !locked {
		_ = lock.Close()
		return nil, errIPTaken
	}

	return &heldIP{lock: lock, ip: ip}, nil
}

// setIPLock holds `held`, which may be nil, and releases the IP it held before if that's another.
func (d *Daemon) setIPLock(held *heldIP) {
	if d.heldIP != nil && d.heldIP != held {
		_ = d.heldIP.lock.Close()
	}

	d.heldIP = held
}
