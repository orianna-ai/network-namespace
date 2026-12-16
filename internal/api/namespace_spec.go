package api

import (
	"cmp"
	"errors"
	"fmt"
	"net/netip"
	"slices"
)

// NamespaceSpec is what a namespace should be.
type NamespaceSpec struct {
	// Routes are the connections allowed into and out of the namespace. With none, nothing reaches
	// commands inside, and they reach nothing outside.
	Routes []Route `json:"routes"`

	// Subnet is the IPv4 subnet of the link between the namespace and its gateway, 192.168.127.0/24
	// if empty. It's private, from /8 to /29, inside 10.0.0.0/8, 172.16.0.0/12, 192.168.0.0/16 or
	// 100.64.0.0/10, with no host bits set. The gateway takes its first host address, the
	// namespace the second, the localhost fallback the third, and the address DNS queries to a
	// loopback resolver go to the fourth.
	Subnet string `json:"subnet,omitempty"`

	// MTU is the largest packet, in bytes, the link between the namespace and its gateway carries,
	// from 68 to 65520, and 65520 if 0. The link never leaves the host, so a large MTU costs
	// nothing and lets TCP send bigger segments, which means fewer packets for the network stack
	// to copy.
	MTU int `json:"mtu,omitempty"`
}

// Defaults and limits for a spec's fixed fields.
const (
	// DefaultSubnet is the subnet of a spec that gives none.
	DefaultSubnet = "192.168.127.0/24"

	// DefaultMTU is the MTU of a spec that gives none.
	DefaultMTU = 65520

	// MinMTU is the smallest MTU, the least IPv4 allows.
	MinMTU = 68

	// MaxMTU is the largest MTU the link takes.
	MaxMTU = 65520

	// DefaultDockerHost is the Docker daemon a route to Docker reaches if neither it nor
	// DOCKER_HOST gives one.
	DefaultDockerHost = "unix:///var/run/docker.sock"

	// DefaultDockerInternalPort is where a route to Docker serves the API inside if it gives none.
	DefaultDockerInternalPort = 2375
)

// WithDefaults fills in the spec's empty fields that have defaults.
func (s NamespaceSpec) WithDefaults() NamespaceSpec {
	if s.Subnet == "" {
		s.Subnet = DefaultSubnet
	}

	if s.MTU == 0 {
		s.MTU = DefaultMTU
	}

	s.Routes = slices.Clone(s.Routes)
	if s.Routes == nil {
		s.Routes = []Route{}
	}

	for i, route := range s.Routes {
		if route.ToDocker != nil {
			docker := *route.ToDocker
			docker.DockerHost = cmp.Or(docker.DockerHost, DefaultDockerHost)
			docker.InternalPort = cmp.Or(docker.InternalPort, DefaultDockerInternalPort)
			s.Routes[i].ToDocker = &docker
		}
	}

	return s
}

// WithDockerHost gives each route to Docker that names no Docker daemon `dockerHost`, if it isn't
// empty: the DOCKER_HOST of whoever adds the route.
func (s NamespaceSpec) WithDockerHost(dockerHost string) NamespaceSpec {
	s.Routes = slices.Clone(s.Routes)

	for i, route := range s.Routes {
		if route.ToDocker != nil && route.ToDocker.DockerHost == "" {
			docker := *route.ToDocker
			docker.DockerHost = dockerHost
			s.Routes[i].ToDocker = &docker
		}
	}

	return s
}

// Validate reports what's wrong with the spec, if anything.
func (s NamespaceSpec) Validate() error {
	var errs []error

	dockers := 0

	for i, route := range s.Routes {
		if err := route.validate(); err != nil {
			errs = append(errs, fmt.Errorf("route %d, %s: %w", i, route, err))
		}

		if route.ToDocker != nil {
			dockers++
		}

		for j, other := range s.Routes[:i] {
			if other.FromHost != nil && other.Clashes(route) {
				errs = append(errs, fmt.Errorf(
					"routes %d, %s, and %d, %s, listen on the same host port: give one",
					j, other, i, route,
				))
			}
		}
	}

	if dockers > 1 {
		errs = append(errs, fmt.Errorf("%d routes to docker: a namespace has at most one", dockers))
	}

	if s.Subnet != "" {
		if err := validateSubnet(s.Subnet); err != nil {
			errs = append(errs, err)
		}
	}

	if s.MTU != 0 && (s.MTU < MinMTU || s.MTU > MaxMTU) {
		errs = append(errs, fmt.Errorf("mtu %d isn't from %d to %d", s.MTU, MinMTU, MaxMTU))
	}

	return errors.Join(errs...)
}

// privateRanges are the IPv4 ranges a namespace's subnet can be in.
var privateRanges = []netip.Prefix{
	netip.MustParsePrefix("10.0.0.0/8"),
	netip.MustParsePrefix("172.16.0.0/12"),
	netip.MustParsePrefix("192.168.0.0/16"),
	netip.MustParsePrefix("100.64.0.0/10"),
}

// validateSubnet reports whether `s` is an IPv4 subnet from /8 to /29 inside a private range, with
// no host bits set, so that one subnet has one spelling.
func validateSubnet(s string) error {
	if !validSubnet(s) {
		return fmt.Errorf(
			"subnet %q isn't a private IPv4 subnet: use one inside 10.0.0.0/8, 172.16.0.0/12, "+
				"192.168.0.0/16 or 100.64.0.0/10, from /8 to /29",
			s,
		)
	}

	if masked := netip.MustParsePrefix(s).Masked(); masked.String() != s {
		return fmt.Errorf("subnet %q has host bits set: use %s", s, masked)
	}

	return nil
}

// validSubnet reports whether `s` is an IPv4 subnet from /8 to /29 inside a private range.
func validSubnet(s string) bool {
	subnet, err := netip.ParsePrefix(s)
	if err != nil || !subnet.Addr().Is4() || subnet.Bits() < 8 || subnet.Bits() > 29 {
		return false
	}

	return slices.ContainsFunc(privateRanges, func(r netip.Prefix) bool {
		return subnet.Bits() >= r.Bits() && r.Contains(subnet.Addr())
	})
}

// WithoutDuplicates merges each route into the first before it of the same key, as AddRoute
// does, and keeps the others in order.
func (s NamespaceSpec) WithoutDuplicates() NamespaceSpec {
	routes := []Route{}
	index := map[string]int{}

	for _, route := range s.Routes {
		if i, ok := index[route.Key()]; ok {
			routes[i] = routes[i].merged(route)
			continue
		}

		index[route.Key()] = len(routes)
		routes = append(routes, route)
	}

	s.Routes = routes

	return s
}

// mergeRoute merges `route` into the spec's route of the same key, as [Route.Key] has it, and
// reports whether it had one.
func (s *NamespaceSpec) mergeRoute(route Route) bool {
	i := slices.IndexFunc(s.Routes, func(r Route) bool { return r.Key() == route.Key() })
	if i < 0 {
		return false
	}

	s.Routes[i] = s.Routes[i].merged(route)

	return true
}

// HasRoute reports whether the spec has a route of the kind `kind`.
func (s NamespaceSpec) HasRoute(kind string) bool {
	return slices.ContainsFunc(s.Routes, func(route Route) bool { return route.Kind() == kind })
}

// AddRoute adds `route`. A route of the same key takes its settings, as [Route.Key] has it.
// Otherwise it replaces the route it would clash with, an inbound route on the same host port and
// address, or it's added.
func (s *NamespaceSpec) AddRoute(route Route) {
	if s.mergeRoute(route) {
		return
	}

	route = route.withDefaultBlocks(false)

	clashes := func(existing Route) bool { return existing.Clashes(route) }
	if i := slices.IndexFunc(s.Routes, clashes); i >= 0 {
		s.Routes[i] = route
		return
	}

	s.Routes = append(s.Routes, route)
}

// WithDefaultBlocks gives each route to the internet that's given no blocked_cidrs
// DefaultBlockedCIDRs, and leaves the others as they are, as a spec that's created or replaces
// another takes them.
func (s NamespaceSpec) WithDefaultBlocks() NamespaceSpec {
	s.Routes = slices.Clone(s.Routes)
	for i, route := range s.Routes {
		s.Routes[i] = route.withDefaultBlocks(true)
	}

	return s
}

// Docker is the spec's route to Docker, if any.
func (s NamespaceSpec) Docker() *ToDocker {
	for _, route := range s.Routes {
		if route.ToDocker != nil {
			return route.ToDocker
		}
	}

	return nil
}
