// Package daemon runs a network namespace: it starts the namespace, carries its routes, and
// applies updates to its spec.
package daemon

import (
	"fmt"
	"log"
	"net"
	"net/netip"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/orianna-ai/network-namespace/internal/api"
	"github.com/orianna-ai/network-namespace/internal/dockerproxy"
	"github.com/orianna-ai/network-namespace/internal/egress"
	"github.com/orianna-ai/network-namespace/internal/netns"
	"github.com/orianna-ai/network-namespace/internal/netstack"
	"github.com/orianna-ai/network-namespace/internal/portforward"
	"github.com/orianna-ai/network-namespace/internal/procnet"
)

// Daemon serves one network namespace.
type Daemon struct {
	name      string
	gateway   netip.Addr
	address   netip.Addr
	localhost netip.Addr

	ns               *netns.Namespace
	stack            *netstack.Stack
	forwarder        *portforward.Forwarder
	routes           []api.Route
	docker           *dockerproxy.Proxy
	dockerEndpoint   api.DockerEndpoint
	dockerPort       uint16
	reverseForwarder *portforward.ReverseForwarder
	policy           atomic.Pointer[egress.Policy]
	denied           sync.Map

	mu       sync.Mutex
	spec     api.Spec
	fallback bool

	closeOnce sync.Once
	done      chan struct{}
}

// Start starts the namespace `name` as `spec` describes.
func Start(name string, spec api.Spec) (*Daemon, error) {
	spec = spec.WithDefaults()
	if err := spec.Validate(); err != nil {
		return nil, err
	}

	subnet := netip.MustParsePrefix(spec.Subnet).Masked()
	d := &Daemon{name: name, gateway: subnet.Addr().Next(), spec: api.Spec{}, done: make(chan struct{})}
	d.address = d.gateway.Next()
	d.localhost = d.address.Next()
	d.policy.Store(&egress.Policy{})

	ns, err := netns.Start(netns.Options{
		Address:  netip.PrefixFrom(d.address, subnet.Bits()),
		Gateway:  d.gateway,
		MTU:      spec.MTU,
		Fallback: d.localhost,
	})
	if err != nil {
		return nil, err
	}
	d.ns = ns

	tap, err := ns.Tap()
	if err != nil {
		ns.Close()
		return nil, fmt.Errorf("take the TAP device: %w", err)
	}

	d.stack, err = netstack.Start(tap, netstack.Config{
		Gateway:   netip.PrefixFrom(d.gateway, subnet.Bits()),
		Addresses: []netip.Addr{d.localhost},
		MTU:       uint32(spec.MTU),
		Dial:      d.dial,
	})
	if err != nil {
		ns.Close()
		return nil, fmt.Errorf("start the network stack: %w", err)
	}

	d.forwarder = portforward.NewForwarder(ns)
	d.reverseForwarder = portforward.NewReverseForwarder(ns)

	d.spec = api.Spec{Subnet: spec.Subnet, MTU: spec.MTU}
	if err := d.Update(spec); err != nil {
		d.Close()
		return nil, err
	}

	go func() {
		<-ns.Done()
		d.Close()
	}()

	return d, nil
}

// Get describes the namespace.
func (d *Daemon) Get() api.Namespace {
	d.mu.Lock()
	spec := d.spec
	d.mu.Unlock()

	return api.Namespace{
		Name: d.name,
		Spec: spec,
		Status: &api.Status{
			Pid:            d.ns.Pid(),
			Address:        d.address.String(),
			Gateway:        d.gateway.String(),
			Routes:         d.routes,
			ListeningPorts: d.listening(),
		},
	}
}

// Update changes the namespace's routes to `spec`'s. Its other fields must be empty or
// what they are.
func (d *Daemon) Update(spec api.Spec) error {
	d.mu.Lock()
	defer d.mu.Unlock()

	if err := d.fixed(spec); err != nil {
		return err
	}

	spec.Subnet, spec.MTU = d.spec.Subnet, d.spec.MTU
	spec = spec.WithDefaults()

	if err := spec.Validate(); err != nil {
		return err
	}

	if err := d.setDocker(spec.Docker()); err != nil {
		return err
	}

	var mappings []portforward.Mapping
	for _, route := range spec.Routes {
		if route.Inbound() {
			mappings = append(mappings, portforward.Mapping{
				HostIP:        route.From.Host.IP,
				HostPort:      route.From.Host.Port,
				NamespacePort: route.To.Namespace.Port,
			})
		}
	}

	listening, err := d.forwarder.Set(mappings)
	if err != nil {
		return err
	}

	routes := make([]api.Route, len(spec.Routes))
	for i, route := range spec.Routes {
		if route.Inbound() {
			host := *route.From.Host
			host.IP, host.Port = listening[0].HostIP, listening[0].HostPort
			route.From.Host, listening = &host, listening[1:]
		}

		routes[i] = route
	}

	if host := spec.HasRouteTo(api.KindHost); host != d.fallback {
		if err := d.ns.SetFallback(host); err != nil {
			return fmt.Errorf("turn the localhost fallback %s: %w", onOff(host), err)
		}

		d.fallback = host
	}

	d.policy.Store(&egress.Policy{
		Routes:    spec.Routes,
		Gateway:   d.gateway,
		Localhost: d.localhost,
		Resolvers: egress.Resolvers("/etc/resolv.conf"),
	})

	d.spec = spec
	d.routes = routes

	return nil
}

// setDocker serves the Docker API inside for `endpoint` on `port`, or stops serving it if `endpoint` is
// nil. A proxy that stays the same keeps serving.
func (d *Daemon) setDocker(endpoint *api.DockerEndpoint, port uint16) error {
	if endpoint != nil && d.docker != nil && *endpoint == d.dockerEndpoint && port == d.dockerPort {
		return nil
	}

	if d.docker != nil {
		d.docker.Close()
		d.docker, d.dockerEndpoint, d.dockerPort = nil, api.DockerEndpoint{}, 0
	}

	if endpoint == nil {
		return nil
	}

	listener, err := d.ns.Listen(fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		return fmt.Errorf("listen for Docker inside: %w", err)
	}

	d.docker = &dockerproxy.Proxy{
		Address:          netip.MustParseAddr(endpoint.Address),
		Upstream:         endpoint.Upstream,
		ReverseForwarder: d.reverseForwarder,
	}
	d.docker.Start(listener)
	d.dockerEndpoint, d.dockerPort = *endpoint, port

	return nil
}

// fixed reports a change to a field update can't change.
func (d *Daemon) fixed(spec api.Spec) error {
	var changed []string

	if spec.Subnet != "" && spec.Subnet != d.spec.Subnet {
		changed = append(changed, "subnet")
	}

	if spec.MTU != 0 && spec.MTU != d.spec.MTU {
		changed = append(changed, "mtu")
	}

	if len(changed) > 0 {
		return fmt.Errorf("can't change %s of a running namespace: delete and create it", strings.Join(changed, ", "))
	}

	return nil
}

// Exec starts `command` inside, with `env` naming the namespace, in `dir`, on `stdio`.
func (d *Daemon) Exec(command, env []string, dir string, stdio [3]*os.File) (*netns.Process, error) {
	d.mu.Lock()
	dockerPort := d.dockerPort
	d.mu.Unlock()

	return d.ns.Exec(command, d.env(env, dockerPort), dir, stdio)
}

// env is a command's environment inside: `env`, naming the namespace, with DOCKER_HOST served
// inside on `dockerPort` with egress to Docker, or moved from the host's loopback to the gateway
// without.
func (d *Daemon) env(env []string, dockerPort uint16) []string {
	env = setEnv(env, "NETWORK_NAMESPACE", d.name)

	if dockerPort != 0 {
		return setEnv(env, "DOCKER_HOST", fmt.Sprintf("tcp://127.0.0.1:%d", dockerPort))
	}

	for _, kv := range env {
		dockerHost, ok := strings.CutPrefix(kv, "DOCKER_HOST=")
		if !ok {
			continue
		}

		if u, err := url.Parse(dockerHost); err == nil && u.Scheme == "tcp" {
			if ip, err := netip.ParseAddr(u.Hostname()); (err == nil && ip.IsLoopback()) || u.Hostname() == "localhost" {
				u.Host = net.JoinHostPort(d.gateway.String(), u.Port())
				env = setEnv(env, "DOCKER_HOST", u.String())
			}
		}
	}

	return env
}

func setEnv(env []string, key string, value string) []string {
	result := slices.DeleteFunc(slices.Clone(env), func(kv string) bool { return strings.HasPrefix(kv, key+"=") })

	return append(result, key+"="+value)
}

// Close ends the namespace and everything in it.
func (d *Daemon) Close() {
	d.closeOnce.Do(func() {
		if d.forwarder != nil {
			d.forwarder.Close()
		}

		d.mu.Lock()
		if d.docker != nil {
			d.docker.Close()
		}
		d.mu.Unlock()

		d.ns.Close()

		if d.stack != nil {
			d.stack.Close()
		}

		close(d.done)
	})
}

// Done is closed when the namespace has ended.
func (d *Daemon) Done() <-chan struct{} {
	return d.done
}

// dial opens a connection a command inside opened out of the namespace, as egress allows.
func (d *Daemon) dial(network string, destination netip.AddrPort) (net.Conn, error) {
	policy := d.policy.Load()

	target, err := policy.Target(destination)
	if err != nil {
		// Log each refused destination once a minute.
		last, _ := d.denied.Load(destination)
		if last, ok := last.(time.Time); !ok || time.Since(last) > time.Minute {
			d.denied.Store(destination, time.Now())
			log.Printf("refused a connection: %v", err)
		}

		return nil, err
	}

	// A connection to 127.0.0.1 inside comes here when the helper hadn't seen anything listen on
	// its port. Something may have started to since, and comes first.
	if network == "tcp" && destination.Addr() == d.localhost && d.listeningInside(destination.Port()) {
		return d.ns.Dial(destination.Port())
	}

	return net.DialTimeout(network, target.String(), 10*time.Second)
}

// listeningInside reports whether something listens on `port` at 127.0.0.1 or a wildcard address
// inside the namespace.
func (d *Daemon) listeningInside(port uint16) bool {
	listeners, err := d.ns.Listeners()
	if err != nil {
		return false
	}

	return slices.ContainsFunc(listeners, func(l procnet.Listener) bool {
		return l.Port == port && (l.Address.IsUnspecified() || l.Address == netip.AddrFrom4([4]byte{127, 0, 0, 1}))
	})
}

// listening lists the ports commands listen on inside, leaving out the namespace's own.
func (d *Daemon) listening() []uint16 {
	listeners, err := d.ns.Listeners()
	if err != nil {
		return []uint16{}
	}

	ours := map[uint16]bool{}
	for _, r := range d.reverseForwarder.List() {
		ours[r.Port] = true
	}

	d.mu.Lock()
	if d.dockerPort != 0 {
		ours[d.dockerPort] = true
	}
	d.mu.Unlock()

	listeners = slices.DeleteFunc(listeners, func(l procnet.Listener) bool { return ours[l.Port] })

	ports := procnet.Ports(listeners)
	if ports == nil {
		ports = []uint16{}
	}

	return ports
}

func onOff(on bool) string {
	if on {
		return "on"
	}

	return "off"
}
