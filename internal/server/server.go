// Package server serves a network namespace: it starts the namespace, carries its ingress and
// egress, and applies updates to its spec.
package server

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
	"github.com/orianna-ai/network-namespace/internal/forward"
	"github.com/orianna-ai/network-namespace/internal/namespace"
	"github.com/orianna-ai/network-namespace/internal/netstack"
	"github.com/orianna-ai/network-namespace/internal/procnet"
)

// Server serves one network namespace.
type Server struct {
	name      string
	gateway   netip.Addr
	address   netip.Addr
	localhost netip.Addr

	ns       *namespace.Namespace
	stack    *netstack.Stack
	forwards *forward.Forwards
	reverses *forward.Reverses
	policy   atomic.Pointer[egress.Policy]
	denied   sync.Map

	mu       sync.Mutex
	spec     api.Spec
	fallback bool

	closeOnce sync.Once
	done      chan struct{}
}

// Start starts the namespace `name` as `spec` describes.
func Start(name string, spec api.Spec) (*Server, error) {
	spec = spec.WithDefaults()
	if err := spec.Validate(); err != nil {
		return nil, err
	}

	subnet := netip.MustParsePrefix(spec.Subnet).Masked()
	s := &Server{name: name, gateway: subnet.Addr().Next(), spec: api.Spec{}, done: make(chan struct{})}
	s.address = s.gateway.Next()
	s.localhost = s.address.Next()
	s.policy.Store(&egress.Policy{})

	ns, err := namespace.Start(namespace.Options{
		Address:  netip.PrefixFrom(s.address, subnet.Bits()),
		Gateway:  s.gateway,
		MTU:      spec.MTU,
		Fallback: s.localhost,
	})
	if err != nil {
		return nil, err
	}
	s.ns = ns

	tap, err := ns.Tap()
	if err != nil {
		ns.Close()
		return nil, fmt.Errorf("take the TAP device: %w", err)
	}

	s.stack, err = netstack.Start(tap, netstack.Config{
		Gateway:   netip.PrefixFrom(s.gateway, subnet.Bits()),
		Addresses: []netip.Addr{s.localhost},
		MTU:       uint32(spec.MTU),
		Dial:      s.dial,
	})
	if err != nil {
		ns.Close()
		return nil, fmt.Errorf("start the network stack: %w", err)
	}

	s.forwards = forward.NewForwards(ns)
	s.reverses = forward.NewReverses(ns)

	if spec.Docker != nil {
		listener, err := ns.Listen("127.0.0.1:2375")
		if err != nil {
			s.Close()
			return nil, fmt.Errorf("listen for Docker inside: %w", err)
		}

		proxy := &dockerproxy.Proxy{
			Address:  netip.MustParseAddr(spec.Docker.Address),
			Upstream: spec.Docker.Upstream,
			Reverses: s.reverses,
		}

		go func() { log.Printf("docker proxy: %v", proxy.Serve(listener)) }()
	}

	s.spec = api.Spec{Docker: spec.Docker, Subnet: spec.Subnet, MTU: spec.MTU}
	if err := s.Update(spec); err != nil {
		s.Close()
		return nil, err
	}

	go func() {
		<-ns.Done()
		s.Close()
	}()

	return s, nil
}

// Get describes the namespace.
func (s *Server) Get() api.NetworkNamespace {
	s.mu.Lock()
	spec := s.spec
	s.mu.Unlock()

	return api.NetworkNamespace{
		Name: s.name,
		Spec: spec,
		Status: &api.Status{
			Pid:       s.ns.Pid(),
			Address:   s.address.String(),
			Gateway:   s.gateway.String(),
			Ingress:   s.forwards.List(),
			Listening: s.listening(),
		},
	}
}

// Update changes the namespace's ingress and egress to `spec`'s. Its other fields must be empty or
// what they are.
func (s *Server) Update(spec api.Spec) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if err := s.fixed(spec); err != nil {
		return err
	}

	spec.Docker, spec.Subnet, spec.MTU = s.spec.Docker, s.spec.Subnet, s.spec.MTU
	spec = spec.WithDefaults()

	if err := spec.Validate(); err != nil {
		return err
	}

	if err := s.forwards.Set(spec.Ingress); err != nil {
		return err
	}

	if host := spec.Allows(api.Host); host != s.fallback {
		if err := s.ns.SetFallback(host); err != nil {
			return fmt.Errorf("turn the localhost fallback %s: %w", onOff(host), err)
		}

		s.fallback = host
	}

	s.policy.Store(&egress.Policy{
		Internet:  spec.Allows(api.Internet),
		Host:      spec.Allows(api.Host),
		Gateway:   s.gateway,
		Localhost: s.localhost,
		Resolvers: egress.Resolvers("/etc/resolv.conf"),
	})

	s.spec = spec

	return nil
}

// fixed reports a change to a field update can't change.
func (s *Server) fixed(spec api.Spec) error {
	var changed []string

	if spec.Docker != nil && (s.spec.Docker == nil || spec.Docker.Address != s.spec.Docker.Address ||
		(spec.Docker.Upstream != "" && spec.Docker.Upstream != s.spec.Docker.Upstream)) {
		changed = append(changed, "docker")
	}

	if spec.Subnet != "" && spec.Subnet != s.spec.Subnet {
		changed = append(changed, "subnet")
	}

	if spec.MTU != 0 && spec.MTU != s.spec.MTU {
		changed = append(changed, "mtu")
	}

	if len(changed) > 0 {
		return fmt.Errorf("can't change %s of a running namespace: delete and create it", strings.Join(changed, ", "))
	}

	return nil
}

// Exec starts `command` inside, with `env` naming the namespace, in `dir`, on `stdio`.
func (s *Server) Exec(command, env []string, dir string, stdio [3]*os.File) (*namespace.Process, error) {
	s.mu.Lock()
	docker := s.spec.Docker != nil
	s.mu.Unlock()

	return s.ns.Exec(command, s.env(env, docker), dir, stdio)
}

// env is a command's environment inside: `env`, naming the namespace, with DOCKER_HOST served
// inside with Docker, or moved from the host's loopback to the gateway without.
func (s *Server) env(env []string, docker bool) []string {
	env = setEnv(env, "NETWORK_NAMESPACE", s.name)

	if docker {
		return setEnv(env, "DOCKER_HOST", "tcp://127.0.0.1:2375")
	}

	for _, kv := range env {
		dockerHost, ok := strings.CutPrefix(kv, "DOCKER_HOST=")
		if !ok {
			continue
		}

		if u, err := url.Parse(dockerHost); err == nil && u.Scheme == "tcp" {
			if ip, err := netip.ParseAddr(u.Hostname()); (err == nil && ip.IsLoopback()) || u.Hostname() == "localhost" {
				u.Host = net.JoinHostPort(s.gateway.String(), u.Port())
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
func (s *Server) Close() {
	s.closeOnce.Do(func() {
		if s.forwards != nil {
			s.forwards.Close()
		}

		s.ns.Close()

		if s.stack != nil {
			s.stack.Close()
		}

		close(s.done)
	})
}

// Done is closed when the namespace has ended.
func (s *Server) Done() <-chan struct{} {
	return s.done
}

// dial opens a connection a command inside opened out of the namespace, as egress allows.
func (s *Server) dial(network string, destination netip.AddrPort) (net.Conn, error) {
	policy := s.policy.Load()

	target, err := policy.Target(destination)
	if err != nil {
		// Log each refused destination once a minute.
		last, _ := s.denied.Load(destination)
		if last, ok := last.(time.Time); !ok || time.Since(last) > time.Minute {
			s.denied.Store(destination, time.Now())
			log.Printf("refused a connection: %v", err)
		}

		return nil, err
	}

	// A connection to 127.0.0.1 inside comes here when the helper hadn't seen anything listen on
	// its port. Something may have started to since, and comes first.
	if network == "tcp" && destination.Addr() == s.localhost && s.listeningInside(destination.Port()) {
		return s.ns.Dial(destination.Port())
	}

	return net.DialTimeout(network, target.String(), 10*time.Second)
}

// listeningInside reports whether something listens on `port` at 127.0.0.1 or a wildcard address
// inside the namespace.
func (s *Server) listeningInside(port uint16) bool {
	listeners, err := s.ns.Listeners()
	if err != nil {
		return false
	}

	return slices.ContainsFunc(listeners, func(l procnet.Listener) bool {
		return l.Port == port && (l.Address.IsUnspecified() || l.Address == netip.AddrFrom4([4]byte{127, 0, 0, 1}))
	})
}

// listening lists the ports commands listen on inside, leaving out the namespace's own.
func (s *Server) listening() []uint16 {
	listeners, err := s.ns.Listeners()
	if err != nil {
		return []uint16{}
	}

	ours := map[uint16]bool{}
	for _, r := range s.reverses.List() {
		ours[r.Port] = true
	}

	s.mu.Lock()
	if s.spec.Docker != nil {
		ours[2375] = true
	}
	s.mu.Unlock()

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
