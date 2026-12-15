package api

import (
	"fmt"
	"strings"
)

// Route lets connections go from one endpoint to another. The namespace is at exactly one end: a
// route from the host into the namespace listens on a host port and carries connections to a port
// inside, and a route out of the namespace lets commands inside reach the host, the internet or
// Docker.
type Route struct {
	From Endpoint `json:"from"`
	To   Endpoint `json:"to"`
}

// Inbound reports whether the route goes into the namespace.
func (r Route) Inbound() bool {
	return r.To.Namespace != nil
}

// Outbound reports whether the route goes out of the namespace.
func (r Route) Outbound() bool {
	return r.From.Namespace != nil
}

// String writes the route as from->to.
func (r Route) String() string {
	return r.From.String() + "->" + r.To.String()
}

// ParseInboundRoute parses a route from the host into the namespace, [[ip:]host_port:]port. A lone
// port is the same port on the host.
func ParseInboundRoute(s string) (Route, error) {
	invalid := fmt.Errorf("%q isn't [[ip:]host_port:]port", s)

	parts := strings.Split(s, ":")
	if len(parts) > 3 {
		return Route{}, invalid
	}

	var ports []uint16

	for _, part := range parts[max(len(parts)-2, 0):] {
		port, err := parsePort(part)
		if err != nil {
			return Route{}, invalid
		}

		ports = append(ports, port)
	}

	route := Route{
		From: Endpoint{Host: &HostEndpoint{Port: ports[0]}},
		To:   Endpoint{Namespace: &NamespaceEndpoint{Port: ports[len(ports)-1]}},
	}

	if len(parts) == 3 {
		route.From.Host.IP = parts[0]
	}

	if route.To.Namespace.Port == 0 {
		return Route{}, invalid
	}

	return route, nil
}

// ParseOutboundRoute parses a route out of the namespace, as where it goes: internet[:port],
// host[:[host_port:]port] or docker:address. host:15432:5432 takes localhost:5432 inside to the
// host's 15432.
func ParseOutboundRoute(s string) (Route, error) {
	kind, options, _ := strings.Cut(s, ":")
	route := Route{From: Endpoint{Namespace: &NamespaceEndpoint{}}}

	switch kind {
	case KindInternet:
		route.To.Internet = &InternetEndpoint{}

		if options != "" {
			port, err := parsePort(options)
			if err != nil {
				return Route{}, err
			}

			route.To.Internet.Port = port
		}

	case KindHost:
		route.To.Host = &HostEndpoint{}

		if options != "" {
			ports := strings.Split(options, ":")
			if len(ports) > 2 {
				return Route{}, fmt.Errorf("%q isn't host[:[host_port:]port]", s)
			}

			for i, part := range ports {
				port, err := parsePort(part)
				if err != nil {
					return Route{}, err
				}

				if i == len(ports)-1 {
					route.From.Namespace.Port = port
				} else {
					route.To.Host.Port = port
				}
			}
		}

	case KindDocker:
		if options == "" {
			return Route{}, fmt.Errorf("%q: docker needs an address, as docker:address", s)
		}

		route.To.Docker = &DockerEndpoint{Address: options}

	default:
		return Route{}, fmt.Errorf("%q: want internet, host or docker:address", s)
	}

	return route, nil
}
