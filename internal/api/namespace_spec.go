package api

import (
	"cmp"
	"errors"
	"fmt"
	"maps"
	"net/netip"
	"slices"
)

// NamespaceSpec is what a namespace should be.
type NamespaceSpec struct {
	// Routes are the connections allowed into and out of the namespace, by name. With none, nothing
	// reaches commands inside, and they reach nothing outside.
	Routes map[string]Route `json:"routes"`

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
)

// WithDefaults fills in the spec's empty fields that have defaults.
func (s NamespaceSpec) WithDefaults() NamespaceSpec {
	if s.Subnet == "" {
		s.Subnet = DefaultSubnet
	}

	if s.MTU == 0 {
		s.MTU = DefaultMTU
	}

	s.Routes = maps.Clone(s.Routes)
	if s.Routes == nil {
		s.Routes = map[string]Route{}
	}

	for name, route := range s.Routes {
		if route.ToDocker != nil {
			docker := *route.ToDocker
			docker.DockerHost = cmp.Or(docker.DockerHost, DefaultDockerHost)
			docker.InternalPort = cmp.Or(docker.InternalPort, DefaultDockerInternalPort)
			route.ToDocker = &docker
			s.Routes[name] = route
		}
	}

	return s
}

// WithDockerHost gives each route to Docker that names no Docker daemon `dockerHost`, if it isn't
// empty: the DOCKER_HOST of whoever adds the route.
func (s NamespaceSpec) WithDockerHost(dockerHost string) NamespaceSpec {
	s.Routes = maps.Clone(s.Routes)

	for name, route := range s.Routes {
		if route.ToDocker != nil && route.ToDocker.DockerHost == "" {
			docker := *route.ToDocker
			docker.DockerHost = dockerHost
			route.ToDocker = &docker
			s.Routes[name] = route
		}
	}

	return s
}

// Validate reports what's wrong with the spec, if anything.
func (s NamespaceSpec) Validate() error {
	var errs []error

	dockers := 0
	names := s.RouteNames()

	for i, name := range names {
		route := s.Routes[name]

		if err := ValidateName(name); err != nil {
			errs = append(errs, fmt.Errorf("route %w", err))
		}

		if err := route.validate(); err != nil {
			errs = append(errs, fmt.Errorf("route %s, %s: %w", name, route, err))
		}

		if route.ToDocker != nil {
			dockers++
		}

		for _, other := range names[:i] {
			if s.Routes[other].Clashes(route) {
				errs = append(errs, fmt.Errorf(
					"routes %s, %s, and %s, %s, listen on the same host port: give one",
					other, s.Routes[other], name, route,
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

// RouteNames are the names of the spec's routes, sorted.
func (s NamespaceSpec) RouteNames() []string {
	return slices.Sorted(maps.Keys(s.Routes))
}

// SortedRoutes are the spec's routes, sorted by name.
func (s NamespaceSpec) SortedRoutes() []Route {
	routes := make([]Route, 0, len(s.Routes))
	for _, name := range s.RouteNames() {
		routes = append(routes, s.Routes[name])
	}

	return routes
}

// HasRoute reports whether the spec has a route of the kind `kind`.
func (s NamespaceSpec) HasRoute(kind string) bool {
	for _, route := range s.Routes {
		if route.Kind() == kind {
			return true
		}
	}

	return false
}

// AddRoute adds `route` as `name`, in place of the route of that name if there is one. It's an
// error, which adds nothing, if it clashes with a route of another name: a from_host route on the
// same host port and address. A route to the internet that names no blocked_cidrs blocks
// DefaultBlockedCIDRs.
func (s *NamespaceSpec) AddRoute(name string, route Route) error {
	if err := CheckClash(s.Routes, name, route); err != nil {
		return err
	}

	if s.Routes == nil {
		s.Routes = map[string]Route{}
	}

	s.Routes[name] = route.withDefaultBlocks()

	return nil
}

// WithDefaultBlocks gives each route to the internet that names no blocked_cidrs
// DefaultBlockedCIDRs, and leaves the others as they are.
func (s NamespaceSpec) WithDefaultBlocks() NamespaceSpec {
	s.Routes = maps.Clone(s.Routes)
	for name, route := range s.Routes {
		s.Routes[name] = route.withDefaultBlocks()
	}

	return s
}

// ToDocker is the spec's route to Docker, if any.
func (s NamespaceSpec) ToDocker() *ToDocker {
	for _, route := range s.Routes {
		if route.ToDocker != nil {
			return route.ToDocker
		}
	}

	return nil
}
