package daemon

import (
	"fmt"
	"log/slog"
	"net"
	"net/netip"
	"slices"
	"sync"

	"github.com/orianna-ai/network-namespace/internal/api"
	"github.com/orianna-ai/network-namespace/internal/dockerproxy"
)

// setDocker serves the Docker API inside as `route` says, or stops serving it if `route` is nil.
// On macOS the proxy listens on the namespace's own alias, and containers publish their ports on
// it too, so localhost inside reaches both through the library, with nothing to forward. A proxy
// that stays the same keeps serving.
func (d *Daemon) setDocker(route *api.ToDocker) error {
	if route == nil {
		d.closeDocker()
		d.published.RemoveAll()

		return nil
	}

	if route.ExternalIP != "" && route.ExternalIP != d.ip.String() {
		return fmt.Errorf("on macOS, a namespace's containers publish on its own address, %s, "+
			"not external_ip %s", d.ip, route.ExternalIP)
	}

	running := *route
	running.ExternalIP = d.ip.String()

	if d.docker != nil && running == d.dockerRoute {
		return nil
	}

	return d.serveDocker(running)
}

// serveDocker serves the Docker API on the namespace's alias as `route` says, in place of the
// proxy that served it before.
func (d *Daemon) serveDocker(route api.ToDocker) error {
	proxy, err := dockerproxy.New(d.name, d.ip, route.DockerHost, d.published)
	if err != nil {
		return err
	}

	d.closeDocker()

	listener, err := net.Listen("tcp", netip.AddrPortFrom(d.ip, route.InternalPort).String())
	if err != nil {
		return fmt.Errorf("listen for Docker inside: %w", err)
	}

	d.docker = proxy
	d.docker.Start(listener)
	d.dockerRoute = route

	return nil
}

// removeDocker removes the namespace's containers, volumes and networks from the Docker daemon of
// `before`, the route to Docker it had, once a change has removed that route or moved it to
// another daemon.
func (d *Daemon) removeDocker(before, after *api.ToDocker) {
	if before == nil || (after != nil && after.DockerHost == before.DockerHost) {
		return
	}

	proxy, err := dockerproxy.New(d.name, netip.Addr{}, before.DockerHost, d.published)
	if err != nil {
		slog.Error("remove the namespace's Docker objects", "err", err)
		return
	}

	proxy.Remove()
}

// closeDocker stops serving the Docker API inside, if it's served.
func (d *Daemon) closeDocker() {
	if d.docker != nil {
		d.docker.Close()
		d.docker, d.dockerRoute = nil, api.ToDocker{}
	}
}

// publishedPorts are the ports the namespace's containers publish on its alias, by container.
// Docker binds them itself, so there's nothing to carry: the proxy tells them here only so that
// get lists them.
type publishedPorts struct {
	// mu guards ports.
	mu sync.Mutex

	// ports are the published ports, by the container that publishes them.
	ports map[string][]uint16
}

// Add notes that the container `owner` publishes `port`.
func (p *publishedPorts) Add(port uint16, _ netip.AddrPort, owner string) error {
	p.mu.Lock()
	defer p.mu.Unlock()

	if p.ports == nil {
		p.ports = map[string][]uint16{}
	}

	if !slices.Contains(p.ports[owner], port) {
		p.ports[owner] = append(p.ports[owner], port)
	}

	return nil
}

// RemoveOwner forgets the ports the container `owner` publishes.
func (p *publishedPorts) RemoveOwner(owner string) {
	p.mu.Lock()
	defer p.mu.Unlock()

	delete(p.ports, owner)
}

// RemoveAll forgets every container's ports.
func (p *publishedPorts) RemoveAll() {
	p.mu.Lock()
	defer p.mu.Unlock()

	p.ports = nil
}

// Owners lists the containers whose ports are noted.
func (p *publishedPorts) Owners() []string {
	p.mu.Lock()
	defer p.mu.Unlock()

	owners := make([]string, 0, len(p.ports))
	for owner := range p.ports {
		owners = append(owners, owner)
	}

	slices.Sort(owners)

	return owners
}

// List lists every container's ports, in order.
func (p *publishedPorts) List() []uint16 {
	p.mu.Lock()
	defer p.mu.Unlock()

	var ports []uint16
	for _, owned := range p.ports {
		ports = append(ports, owned...)
	}

	slices.Sort(ports)

	return slices.Compact(ports)
}
