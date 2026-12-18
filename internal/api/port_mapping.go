package api

import (
	"cmp"
	"fmt"
	"net/netip"
	"slices"
)

// The kinds of route a port mapping can come from, as port names them.
const (
	// PortKindFromHost is a mapping from a host port to a port inside.
	PortKindFromHost = "from-host"

	// PortKindToHost is a mapping from a port inside to a host port.
	PortKindToHost = "to-host"
)

// PortMapping is the address a client on one side of a namespace dials to reach a port on the
// other side, as port prints it.
type PortMapping struct {
	// Kind is the kind of route that maps the port: PortKindFromHost or PortKindToHost.
	Kind string `json:"kind"`

	// Port is the port a server listens on: inside for from-host, on the host for to-host.
	Port uint16 `json:"port"`

	// Protocol is the port's protocol, always "tcp".
	Protocol string `json:"protocol"`

	// Address is the IP and port to dial to reach Port from the other side: on the host for
	// from-host, inside for to-host.
	Address string `json:"address"`
}

// String writes the mapping as port lists it: "from-host 3000/tcp -> 127.0.0.1:49153" for a
// server inside that the host reaches at 127.0.0.1:49153, or "to-host 5432/tcp <- 127.0.0.1:15432"
// for a server on the host that commands inside reach at 127.0.0.1:15432.
func (m PortMapping) String() string {
	arrow := "->"
	if m.Kind == PortKindToHost {
		arrow = "<-"
	}

	return fmt.Sprintf("%s %d/%s %s %s", m.Kind, m.Port, m.Protocol, arrow, m.Address)
}

// PortMappings are the mappings that `routes`, a namespace's status.routes, make, sorted by kind,
// port and address: one for each from_host route, and one for each to_host route for a port. A
// to_host route for every port maps each host port to the same port inside, too many to list:
// [FindPortMappings] answers for it.
func PortMappings(routes map[string][]Route) []PortMapping {
	mappings := []PortMapping{}

	for _, realized := range routes {
		for _, route := range realized {
			if mapping, ok := portMapping(route); ok {
				mappings = append(mappings, mapping)
			}
		}
	}

	return sorted(mappings)
}

// FindPortMappings are the mappings of `routes`, a namespace's status.routes, of the kind `kind`
// for the port `port`, as PortMappings sorts them. For to-host, a to_host route for every port maps
// `port` to the same port inside, unless a to_host route for that port inside takes it over.
func FindPortMappings(routes map[string][]Route, kind string, port uint16) []PortMapping {
	found := slices.DeleteFunc(PortMappings(routes), func(m PortMapping) bool {
		return m.Kind != kind || m.Port != port
	})

	if kind == PortKindToHost && everyPortToHost(routes, port) {
		found = append(found, toHostMapping(port, port))
	}

	return sorted(found)
}

// sorted is `mappings` sorted by kind, port and address, each once.
func sorted(mappings []PortMapping) []PortMapping {
	slices.SortFunc(mappings, func(a, b PortMapping) int {
		return cmp.Or(cmp.Compare(a.Kind, b.Kind), cmp.Compare(a.Port, b.Port),
			cmp.Compare(a.Address, b.Address))
	})

	return slices.Compact(mappings)
}

// everyPortToHost reports whether a to_host route for every port in `routes` maps the host port
// `port` to the same port inside: whether there is one, and no to_host route for `port` inside.
func everyPortToHost(routes map[string][]Route, port uint16) bool {
	every := false

	for _, realized := range routes {
		for _, route := range realized {
			switch {
			case route.ToHost == nil:
			case route.ToHost.InternalPort == 0:
				every = true
			case route.ToHost.InternalPort == port:
				return false
			}
		}
	}

	return every
}

// portMapping is the mapping `route`, as status.routes lists it, makes, if it makes one: a
// from_host route's, or a to_host route's for a port.
func portMapping(route Route) (PortMapping, bool) {
	switch {
	case route.FromHost != nil && !route.FromHost.EveryPort():
		return PortMapping{
			Kind:     PortKindFromHost,
			Port:     route.FromHost.InternalPort,
			Protocol: "tcp",
			Address:  route.FromHost.HostAddress().String(),
		}, true
	case route.ToHost != nil && route.ToHost.InternalPort != 0:
		realized := route.ToHost.Realized()
		return toHostMapping(realized.ExternalPort, realized.InternalPort), true
	default:
		return PortMapping{}, false
	}
}

// toHostMapping is the mapping of the host port `hostPort` from `internalPort` on localhost inside.
func toHostMapping(hostPort, internalPort uint16) PortMapping {
	return PortMapping{
		Kind:     PortKindToHost,
		Port:     hostPort,
		Protocol: "tcp",
		Address:  netip.AddrPortFrom(Localhost, internalPort).String(),
	}
}
