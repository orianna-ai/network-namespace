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
	// if empty. The gateway takes its first host address, the namespace the second, the
	// localhost fallback the third, and the address DNS queries to a loopback resolver go to the
	// fourth.
	Subnet string `json:"subnet,omitempty"`

	// MTU is the largest packet, in bytes, the link between the namespace and its gateway carries,
	// 65520 if 0. The link never leaves the host, so a large MTU costs nothing and lets TCP send
	// bigger segments, which means fewer packets for the network stack to copy.
	MTU int `json:"mtu,omitempty"`
}

// Defaults for a spec's fixed fields.
const (
	DefaultSubnet                = "192.168.127.0/24"
	DefaultMTU                   = 65520
	DefaultDockerExternalAddress = "127.0.0.1:2375"
	DefaultDockerInternalPort    = 2375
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
		if route.ToDocker != nil {
			docker := *route.ToDocker
			docker.ExternalAddress = cmp.Or(docker.ExternalAddress, DefaultDockerExternalAddress)
			docker.InternalPort = cmp.Or(docker.InternalPort, DefaultDockerInternalPort)
			s.Routes[i].ToDocker = &docker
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

		if route.ToDocker != nil {
			dockers++
		}
	}

	if dockers > 1 {
		errs = append(errs, fmt.Errorf("%d routes to docker: a namespace has at most one", dockers))
	}

	if s.Subnet != "" {
		subnet, err := netip.ParsePrefix(s.Subnet)
		if err != nil || !subnet.Addr().Is4() || subnet.Bits() > 29 {
			errs = append(
				errs,
				fmt.Errorf("subnet %q isn't an IPv4 subnet of at least 8 addresses", s.Subnet),
			)
		}
	}

	return errors.Join(errs...)
}

func (r Route) validate() error {
	switch {
	case r.Kind() == "":
		return fmt.Errorf(
			"set exactly one of %s, %s, %s and %s",
			KindFromHost,
			KindToInternet,
			KindToHost,
			KindToDocker,
		)

	case r.FromHost != nil:
		if r.FromHost.InternalPort == 0 {
			return fmt.Errorf("a route from the host needs its port inside")
		}

		if r.FromHost.ExternalIP != "" {
			if _, err := netip.ParseAddr(r.FromHost.ExternalIP); err != nil {
				return err
			}
		}

	case r.ToHost != nil:
		if r.ToHost.InternalPort == 0 && r.ToHost.ExternalPort != 0 {
			return fmt.Errorf("a route to a host port needs the port inside it maps to")
		}

	case r.ToDocker != nil:
		localhost := netip.AddrFrom4([4]byte{127, 0, 0, 1})

		ip, err := netip.ParseAddr(r.ToDocker.ExternalIP)
		if err != nil || !ip.Is4() || !ip.IsLoopback() || ip == localhost {
			return fmt.Errorf(
				"docker external_ip %q isn't a loopback address other than 127.0.0.1, "+
					"such as 127.0.0.2",
				r.ToDocker.ExternalIP,
			)
		}
	}

	return nil
}

// HasRoute reports whether the spec has a route of the kind `kind`.
func (s Spec) HasRoute(kind string) bool {
	return slices.ContainsFunc(s.Routes, func(route Route) bool { return route.Kind() == kind })
}

// AddRoute adds `route`. It replaces the route it would clash with, if any: an inbound route on
// the same host port and address, or the route to Docker. A route the spec already has is left as
// it is.
func (s *Spec) AddRoute(route Route) {
	if slices.ContainsFunc(
		s.Routes,
		func(existing Route) bool { return reflect.DeepEqual(existing, route) },
	) {
		return
	}

	clashes := func(existing Route) bool { return clash(existing, route) }
	if i := slices.IndexFunc(s.Routes, clashes); i >= 0 {
		s.Routes[i] = route
		return
	}

	s.Routes = append(s.Routes, route)
}

// clash reports whether `a` and `b` can't both be routes: two inbound routes listening on the same
// host port and address, or two routes to Docker.
func clash(a, b Route) bool {
	if a.ToDocker != nil && b.ToDocker != nil {
		return true
	}

	if a.FromHost == nil || b.FromHost == nil || a.FromHost.ExternalPort == 0 ||
		a.FromHost.ExternalPort != b.FromHost.ExternalPort {
		return false
	}

	wildcard := func(ip string) bool { return ip == "" || ip == "0.0.0.0" }

	return a.FromHost.ExternalIP == b.FromHost.ExternalIP || wildcard(a.FromHost.ExternalIP) ||
		wildcard(b.FromHost.ExternalIP)
}

// Docker is the spec's route to Docker, if any.
func (s Spec) Docker() *ToDocker {
	for _, route := range s.Routes {
		if route.ToDocker != nil {
			return route.ToDocker
		}
	}

	return nil
}
