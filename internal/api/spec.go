package api

import (
	"cmp"
	"errors"
	"fmt"
	"net/netip"
	"reflect"
	"slices"
)

// Spec is what a namespace should be.
type Spec struct {
	// Routes are the connections allowed into and out of the namespace. With none, nothing reaches
	// commands inside, and they reach nothing outside.
	Routes []Route `json:"routes"`

	// Subnet is the IPv4 subnet of the link between the namespace and its gateway, 192.168.127.0/24
	// if empty. The gateway takes its first host address, the namespace the second, and the
	// localhost fallback the third.
	Subnet string `json:"subnet,omitempty"`

	// MTU is the largest packet, in bytes, the link between the namespace and its gateway carries,
	// 65520 if 0. The link never leaves the host, so a large MTU costs nothing and lets TCP send
	// bigger segments, which means fewer packets for the network stack to copy.
	MTU int `json:"mtu,omitempty"`
}

// Defaults for a spec's fixed fields.
const (
	DefaultSubnet         = "192.168.127.0/24"
	DefaultMTU            = 65520
	DefaultDockerUpstream = "127.0.0.1:2375"
	DefaultDockerPort     = 2375
)

// WithDefaults fills in the spec's empty fields that have defaults.
func (s Spec) WithDefaults() Spec {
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
		if route.To.Docker != nil && route.To.Docker.Upstream == "" {
			docker := *route.To.Docker
			docker.Upstream = DefaultDockerUpstream
			s.Routes[i].To.Docker = &docker
		}
	}

	return s
}

// Validate reports what's wrong with the spec, if anything.
func (s Spec) Validate() error {
	var errs []error

	dockers := 0

	for i, route := range s.Routes {
		if err := route.validate(); err != nil {
			errs = append(errs, fmt.Errorf("route %d, %s: %w", i, route, err))
		}

		if route.To.Docker != nil {
			dockers++
		}
	}

	if dockers > 1 {
		errs = append(errs, fmt.Errorf("%d routes to docker: a namespace has at most one", dockers))
	}

	if s.Subnet != "" {
		subnet, err := netip.ParsePrefix(s.Subnet)
		if err != nil || !subnet.Addr().Is4() || subnet.Bits() > 29 {
			errs = append(errs, fmt.Errorf("subnet %q isn't an IPv4 subnet of at least 8 addresses", s.Subnet))
		}
	}

	return errors.Join(errs...)
}

func (r Route) validate() error {
	from, to := r.From.Kind(), r.To.Kind()

	switch {
	case from == "" || to == "":
		return fmt.Errorf("set exactly one kind of endpoint at each end")

	case from == KindHost && to == KindNamespace:
		if r.To.Namespace.Port == 0 {
			return fmt.Errorf("a route into the namespace needs its port inside")
		}

		if r.From.Host.IP != "" {
			if _, err := netip.ParseAddr(r.From.Host.IP); err != nil {
				return err
			}
		}

	case from == KindNamespace && to == KindHost:
		if r.To.Host.IP != "" {
			return fmt.Errorf("a route to the host always reaches its localhost: leave out ip")
		}

		if r.From.Namespace.Port == 0 && r.To.Host.Port != 0 {
			return fmt.Errorf("a route to a host port needs the port inside it comes from")
		}

	case from == KindNamespace && to == KindInternet:
		if r.From.Namespace.Port != 0 {
			return fmt.Errorf("a route to the internet takes its port on the internet: leave out the namespace's")
		}

	case from == KindNamespace && to == KindDocker:
		if _, err := netip.ParseAddr(r.To.Docker.Address); err != nil {
			return fmt.Errorf("docker address: %w", err)
		}

	default:
		return fmt.Errorf("routes go from the host to the namespace, or from the namespace to the host, the internet or docker")
	}

	return nil
}

// HasRouteTo reports whether a route goes out of the namespace to an endpoint of the kind `kind`.
func (s Spec) HasRouteTo(kind string) bool {
	return slices.ContainsFunc(s.Routes, func(route Route) bool { return route.Outbound() && route.To.Kind() == kind })
}

// AddRoute adds `route`, unless the spec has it.
func (s *Spec) AddRoute(route Route) {
	if !slices.ContainsFunc(s.Routes, func(existing Route) bool { return reflect.DeepEqual(existing, route) }) {
		s.Routes = append(s.Routes, route)
	}
}

// RemoveRoutesTo removes the routes out of the namespace to endpoints of the kind `kind`.
func (s *Spec) RemoveRoutesTo(kind string) {
	s.Routes = slices.DeleteFunc(slices.Clone(s.Routes), func(route Route) bool {
		return route.Outbound() && route.To.Kind() == kind
	})
}

// Docker is the spec's route to Docker, if any, and the port inside that serves it.
func (s Spec) Docker() (*DockerEndpoint, uint16) {
	for _, route := range s.Routes {
		if route.To.Docker != nil {
			return route.To.Docker, cmp.Or(route.From.Namespace.Port, DefaultDockerPort)
		}
	}

	return nil, 0
}
