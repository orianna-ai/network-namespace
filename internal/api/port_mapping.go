package api

import (
	"cmp"
	"fmt"
	"maps"
	"net/netip"
	"slices"

	"github.com/orianna-ai/network-namespace/internal/dnsfilter"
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

// PortMappings are the mappings that `status`'s routes make, sorted by kind, port and address: one
// for each from_host route, and one for each port a to_host route for a port carries to the host.
// A to_host route for every port maps each host port to the same port inside, too many to list:
// [FindPortMappings] answers for it.
func PortMappings(status NamespaceStatus) []PortMapping {
	mappings := []PortMapping{}
	routes := inOrder(status.Routes)

	for _, route := range routes {
		switch {
		case route.FromHost != nil:
			mappings = append(mappings, PortMapping{
				Kind:     PortKindFromHost,
				Port:     route.FromHost.InternalPort,
				Protocol: "tcp",
				Address:  route.FromHost.HostAddress().String(),
			})
		case route.ToHost != nil && route.ToHost.InternalPort != 0:
			inside := route.ToHost.InternalPort
			if host, _ := ToHostPort(routes, inside); host == route.ToHost.Realized().ExternalPort {
				mappings = append(mappings, toHostMapping(status, host, inside))
			}
		}
	}

	return sorted(mappings)
}

// FindPortMappings are the mappings of `status`'s routes of the kind `kind` for the port `port`, as
// PortMappings sorts them. For to-host, a to_host route for every port maps `port` to the same
// port inside, unless a to_host route for that port inside takes it over.
func FindPortMappings(status NamespaceStatus, kind string, port uint16) []PortMapping {
	found := slices.DeleteFunc(PortMappings(status), func(m PortMapping) bool {
		return m.Kind != kind || m.Port != port
	})

	if kind == PortKindToHost {
		if host, ok := ToHostPort(inOrder(status.Routes), port); ok && host == port {
			found = append(found, toHostMapping(status, port, port))
		}
	}

	return sorted(found)
}

// toHostMapping is the mapping of the host port `hostPort` from `internalPort` inside: on
// localhost, or on the gateway if localhost's `internalPort` is taken inside.
func toHostMapping(status NamespaceStatus, hostPort, internalPort uint16) PortMapping {
	ip := Localhost
	if gateway, err := netip.ParseAddr(status.GatewayIP); err == nil &&
		takenInside(status, internalPort) {
		ip = gateway
	}

	return PortMapping{
		Kind:     PortKindToHost,
		Port:     hostPort,
		Protocol: "tcp",
		Address:  netip.AddrPortFrom(ip, internalPort).String(),
	}
}

// takenInside reports whether something inside may answer on localhost's `port`, which a
// connection there then reaches in place of the host: a command listening on it, the Docker API of
// a to_docker route, which status.listening_ports leaves out, or, on port 53, the namespace's DNS,
// which takes over the host's loopback resolvers, such as 127.0.0.1, which status doesn't show.
func takenInside(status NamespaceStatus, port uint16) bool {
	return port == dnsfilter.Port || slices.Contains(status.ListeningPorts, port) ||
		slices.ContainsFunc(inOrder(status.Routes), func(route Route) bool {
			return route.ToDocker != nil && route.ToDocker.InternalPort == port
		})
}

// inOrder are `routes`, status.routes, in the order the namespace checks them: by name.
func inOrder(routes map[string][]Route) []Route {
	var ordered []Route
	for _, name := range slices.Sorted(maps.Keys(routes)) {
		ordered = append(ordered, routes[name]...)
	}

	return ordered
}

// sorted is `mappings` sorted by kind, port and address, each once.
func sorted(mappings []PortMapping) []PortMapping {
	slices.SortFunc(mappings, func(a, b PortMapping) int {
		return cmp.Or(cmp.Compare(a.Kind, b.Kind), cmp.Compare(a.Port, b.Port),
			cmp.Compare(a.Address, b.Address))
	})

	return slices.Compact(mappings)
}
