package api

import (
	"fmt"
	"strconv"
	"strings"
)

// Route is one way connections go into or out of the namespace. Exactly one field is set, and each
// kind has its own type with only the options that mean something for it.
type Route struct {
	FromHost   *FromHost   `json:"from_host,omitempty"`
	ToInternet *ToInternet `json:"to_internet,omitempty"`
	ToHost     *ToHost     `json:"to_host,omitempty"`
	ToDocker   *ToDocker   `json:"to_docker,omitempty"`
}

// FromHost listens on a host port and carries each connection to a port inside.
type FromHost struct {
	ExternalIP   string `json:"external_ip,omitempty"` // every address if empty
	ExternalPort uint16 `json:"external_port"`         // a free port if 0, which status shows
	InternalPort uint16 `json:"internal_port"`
}

// ToInternet lets commands inside reach public addresses, and the host's DNS resolvers.
type ToInternet struct {
	ExternalPort uint16 `json:"external_port,omitempty"` // every port if 0
}

// ToHost lets commands inside reach the host's localhost: at the gateway address, and at 127.0.0.1
// on any port nothing inside listens on.
type ToHost struct {
	InternalPort uint16 `json:"internal_port,omitempty"` // every port if 0
	ExternalPort uint16 `json:"external_port,omitempty"` // the same as internal_port if 0
}

// ToDocker serves a Docker daemon's API inside, at DOCKER_HOST. Containers publish their ports on
// `external_ip` on the host, and those ports reach localhost inside.
type ToDocker struct {
	InternalPort    uint16 `json:"internal_port,omitempty"`    // the API inside: 2375 if 0
	ExternalAddress string `json:"external_address,omitempty"` // the daemon on the host: 127.0.0.1:2375 if empty
	ExternalIP      string `json:"external_ip"`                // where containers publish their ports on the host
}

// The kinds of route, by their field's name.
const (
	KindFromHost   = "from_host"
	KindToInternet = "to_internet"
	KindToHost     = "to_host"
	KindToDocker   = "to_docker"
)

// Kind is the name of the route's kind, or "" if it has none or several.
func (r Route) Kind() string {
	var kinds []string

	if r.FromHost != nil {
		kinds = append(kinds, KindFromHost)
	}

	if r.ToInternet != nil {
		kinds = append(kinds, KindToInternet)
	}

	if r.ToHost != nil {
		kinds = append(kinds, KindToHost)
	}

	if r.ToDocker != nil {
		kinds = append(kinds, KindToDocker)
	}

	if len(kinds) != 1 {
		return ""
	}

	return kinds[0]
}

// String writes the route as the command line does: [external_ip:]external_port:internal_port in, and internet[:external_port],
// host[:[external_port:]internal_port] or docker:address out.
func (r Route) String() string {
	switch {
	case r.FromHost != nil:
		s := fmt.Sprintf("%d:%d", r.FromHost.ExternalPort, r.FromHost.InternalPort)
		if r.FromHost.ExternalIP != "" {
			s = r.FromHost.ExternalIP + ":" + s
		}

		return "in " + s

	case r.ToInternet != nil:
		return "out " + withPorts("internet", 0, r.ToInternet.ExternalPort)

	case r.ToHost != nil:
		return "out " + withPorts("host", r.ToHost.ExternalPort, r.ToHost.InternalPort)

	case r.ToDocker != nil:
		return "out docker:" + r.ToDocker.ExternalIP

	default:
		return "?"
	}
}

func withPorts(name string, hostPort, port uint16) string {
	if hostPort != 0 {
		return fmt.Sprintf("%s:%d:%d", name, hostPort, port)
	}

	if port != 0 {
		return fmt.Sprintf("%s:%d", name, port)
	}

	return name
}

// ParseInboundRoute parses a route from the host, as [[external_ip:]external_port:]internal_port. A lone port listens on
// the same port on the host.
func ParseInboundRoute(s string) (Route, error) {
	invalid := fmt.Errorf("%q isn't [[external_ip:]external_port:]internal_port", s)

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

	route := &FromHost{ExternalPort: ports[0], InternalPort: ports[len(ports)-1]}

	if len(parts) == 3 {
		route.ExternalIP = parts[0]
	}

	if route.InternalPort == 0 {
		return Route{}, invalid
	}

	return Route{FromHost: route}, nil
}

// ParseOutboundRoute parses a route out of the namespace, as where it goes: internet[:external_port],
// host[:[external_port:]internal_port] or docker:address. host:15432:5432 takes localhost:5432 inside to the
// host's 15432.
func ParseOutboundRoute(s string) (Route, error) {
	name, options, _ := strings.Cut(s, ":")

	switch name {
	case "internet":
		route := &ToInternet{}

		if options != "" {
			port, err := parsePort(options)
			if err != nil {
				return Route{}, err
			}

			route.ExternalPort = port
		}

		return Route{ToInternet: route}, nil

	case "host":
		route := &ToHost{}

		if options != "" {
			ports := strings.Split(options, ":")
			if len(ports) > 2 {
				return Route{}, fmt.Errorf("%q isn't host[:[external_port:]internal_port]", s)
			}

			for i, part := range ports {
				port, err := parsePort(part)
				if err != nil {
					return Route{}, err
				}

				if i == len(ports)-1 {
					route.InternalPort = port
				} else {
					route.ExternalPort = port
				}
			}
		}

		return Route{ToHost: route}, nil

	case "docker":
		if options == "" {
			return Route{}, fmt.Errorf("%q: docker needs an address, as docker:address", s)
		}

		return Route{ToDocker: &ToDocker{ExternalIP: options}}, nil

	default:
		return Route{}, fmt.Errorf("%q: want internet, host or docker:address", s)
	}
}

// OutboundKind is the kind of route out to `name`: internet, host or docker.
func OutboundKind(name string) (string, error) {
	switch name {
	case "internet":
		return KindToInternet, nil
	case "host":
		return KindToHost, nil
	case "docker":
		return KindToDocker, nil
	default:
		return "", fmt.Errorf("%q: want internet, host or docker", name)
	}
}

func parsePort(s string) (uint16, error) {
	port, err := strconv.ParseUint(s, 10, 16)
	if err != nil {
		return 0, fmt.Errorf("%q isn't a port", s)
	}

	return uint16(port), nil
}
