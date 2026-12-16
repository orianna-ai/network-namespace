//go:build linux

package daemon

import (
	"errors"
	"fmt"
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
// route's external IP is locked while the namespace uses it, so another namespace can't. A route
// that names none keeps the one the namespace holds, or gets a free one.
func (d *Daemon) setDocker(route *api.ToDocker) error {
	if route != nil && d.docker != nil && sameDocker(*route, d.dockerRoute) {
		return nil
	}

	if route == nil {
		d.closeDocker()
		d.outbound.Close()
		d.setIPLock(nil)

		return nil
	}

	lock, ip, err := d.lockExternalIP(route)
	if err != nil {
		return err
	}

	d.closeDocker()

	listener, err := d.ns.Listen(fmt.Sprintf("127.0.0.1:%d", route.InternalPort))
	if err != nil {
		if lock != d.ipLock {
			_ = lock.Close()
		}

		return fmt.Errorf("listen for Docker inside: %w", err)
	}

	d.setIPLock(lock)

	running := *route
	running.ExternalIP = ip.String()

	d.docker = &dockerproxy.Proxy{
		Name:       d.name,
		ExternalIP: ip,
		DockerHost: route.DockerHost,
		Outbound:   d.outbound,
	}
	d.docker.Start(listener)
	d.dockerRoute = running

	return nil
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

// lockExternalIP reserves `route`'s external IP for this namespace, unless it holds it already,
// and returns the lock to hold while `route` is the route to Docker, and the IP. A route that names
// no IP keeps the one the namespace holds, or gets the first free one. Docker, not the daemon,
// binds the ports containers publish on the external IP, so two namespaces sharing one would never
// see a bind fail.
func (d *Daemon) lockExternalIP(route *api.ToDocker) (*flock.Flock, netip.Addr, error) {
	if route.ExternalIP != "" {
		ip := netip.MustParseAddr(route.ExternalIP)

		lock, err := d.tryLockIP(ip)
		if errors.Is(err, errIPTaken) {
			err = fmt.Errorf(
				"docker external_ip %s is another namespace's: give each namespace its own",
				ip,
			)
		}

		return lock, ip, err
	}

	if d.ipLock != nil {
		return d.ipLock, netip.MustParseAddr(d.dockerRoute.ExternalIP), nil
	}

	for ip := firstPickedIP; ip.Compare(lastPickedIP) <= 0; ip = ip.Next() {
		lock, err := d.tryLockIP(ip)
		if err == nil {
			return lock, ip, nil
		}

		if !errors.Is(err, errIPTaken) {
			return nil, netip.Addr{}, err
		}
	}

	return nil, netip.Addr{}, fmt.Errorf("no free docker external_ip from %s to %s",
		firstPickedIP, lastPickedIP)
}

// errIPTaken is returned when another namespace holds an external IP.
var errIPTaken = errors.New("another namespace holds the IP")

// tryLockIP locks `ip` for this namespace, unless it holds it already, and returns the lock, or
// errIPTaken if another namespace holds it.
func (d *Daemon) tryLockIP(ip netip.Addr) (*flock.Flock, error) {
	path := paths.IPLock(d.root, ip.String())
	if d.ipLock != nil && d.ipLock.Path() == path {
		return d.ipLock, nil
	}

	if err := os.MkdirAll(paths.IPDir(d.root, ip.String()), 0o700); err != nil {
		return nil, err
	}

	lock := flock.New(path)

	locked, err := lock.TryLock()
	if err != nil {
		_ = lock.Close()
		return nil, fmt.Errorf("lock %s: %w", ip, err)
	}

	if !locked {
		_ = lock.Close()
		return nil, errIPTaken
	}

	return lock, nil
}

// setIPLock holds `lock`, which may be nil, and releases the lock it held before if that's another.
func (d *Daemon) setIPLock(lock *flock.Flock) {
	if d.ipLock != nil && d.ipLock != lock {
		_ = d.ipLock.Close()
	}

	d.ipLock = lock
}
