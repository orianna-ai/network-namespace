package api

import (
	"fmt"
	"net/netip"
	"strconv"
	"strings"
)

// Route is one way connections go into or out of the namespace. Exactly one field is set, and each
// kind has its own type with only the options that mean something for it.
type Route struct {
	// FromHost carries connections from a host port to a port inside.
	FromHost *FromHost `json:"from_host,omitempty"`

	// ToInternet lets commands inside reach public addresses.
	ToInternet *ToInternet `json:"to_internet,omitempty"`

	// ToHost lets commands inside reach the host's localhost.
	ToHost *ToHost `json:"to_host,omitempty"`

	// ToDocker serves the host's Docker API inside.
	ToDocker *ToDocker `json:"to_docker,omitempty"`
}

// FromHost listens on a host port and carries each connection to a port inside.
type FromHost struct {
	// ExternalIP is the host address it listens on, every address if empty.
	ExternalIP string `json:"external_ip,omitempty"`

	// ExternalPort is the host port it listens on. If 0, it takes a free port, which status shows.
	ExternalPort uint16 `json:"external_port"`

	// InternalPort is the port inside that connections go to.
	InternalPort uint16 `json:"internal_port"`
}

func (f FromHost) validate() error {
	if f.InternalPort == 0 {
		return fmt.Errorf("a route from the host needs its port inside")
	}

	if f.ExternalIP != "" {
		if _, err := netip.ParseAddr(f.ExternalIP); err != nil {
			return err
		}
	}

	return nil
}

// ToInternet lets commands inside reach public addresses, and the host's DNS resolvers.
type ToInternet struct {
	// ExternalPort is the only port they may reach, or every port if 0.
	ExternalPort uint16 `json:"external_port,omitempty"`
}

// ToHost lets commands inside reach the host's localhost: at the gateway address, and at 127.0.0.1
// on any port nothing inside listens on.
type ToHost struct {
	// InternalPort is the only port inside that reaches the host, or every port if 0.
	InternalPort uint16 `json:"internal_port,omitempty"`

	// ExternalPort is the host port InternalPort reaches, the same port if 0.
	ExternalPort uint16 `json:"external_port,omitempty"`
}

func (t ToHost) validate() error {
	if t.InternalPort == 0 && t.ExternalPort != 0 {
		return fmt.Errorf("a route to a host port needs the port inside it maps to")
	}

	return nil
}

// ToDocker serves a Docker daemon's API inside, at DOCKER_HOST. Containers publish their ports on
// `external_ip` on the host, and those ports reach localhost inside.
type ToDocker struct {
	// InternalPort is where the API listens inside, 2375 if 0.
	InternalPort uint16 `json:"internal_port,omitempty"`

	// ExternalAddress is the Docker daemon on the host, 127.0.0.1:2375 if empty.
	ExternalAddress string `json:"external_address,omitempty"`

	// ExternalIP is where containers publish their ports on the host.
	ExternalIP string `json:"external_ip"`
}

func (t ToDocker) validate() error {
	localhost := netip.AddrFrom4([4]byte{127, 0, 0, 1})

	ip, err := netip.ParseAddr(t.ExternalIP)
	if err != nil || !ip.Is4() || !ip.IsLoopback() || ip == localhost {
		return fmt.Errorf(
			"docker external_ip %q isn't a loopback address other than 127.0.0.1, "+
				"such as 127.0.0.2",
			t.ExternalIP,
		)
	}

	return nil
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
	kind, set := "", 0

	if r.FromHost != nil {
		kind, set = KindFromHost, set+1
	}

	if r.ToInternet != nil {
		kind, set = KindToInternet, set+1
	}

	if r.ToHost != nil {
		kind, set = KindToHost, set+1
	}

	if r.ToDocker != nil {
		kind, set = KindToDocker, set+1
	}

	if set != 1 {
		return ""
	}

	return kind
}

// String writes the route as list shows it: "in [external_ip:]external_port:internal_port", with
// an IPv6 external_ip in brackets, or
// "out internet[:external_port]", "out host[:[external_port:]internal_port]" or
// "out docker:external_ip".
func (r Route) String() string {
	switch {
	case r.FromHost != nil:
		s := fmt.Sprintf("%d:%d", r.FromHost.ExternalPort, r.FromHost.InternalPort)

		switch ip := r.FromHost.ExternalIP; {
		case strings.Contains(ip, ":"):
			s = "[" + ip + "]:" + s
		case ip != "":
			s = ip + ":" + s
		}

		return "in " + s

	case r.ToInternet != nil:
		return "out " + withPorts("internet", 0, r.ToInternet.ExternalPort)

	case r.ToHost != nil:
		return "out " + withPorts("host", r.ToHost.ExternalPort, r.ToHost.InternalPort)

	case r.ToDocker != nil:
		return "out docker:" + r.ToDocker.ExternalIP

	default:
		return "an empty route"
	}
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
		return r.FromHost.validate()

	case r.ToHost != nil:
		return r.ToHost.validate()

	case r.ToDocker != nil:
		return r.ToDocker.validate()

	default:
		return nil
	}
}

// Clash reports whether `a` and `b` can't both be routes: two inbound routes listening on the same
// host port and address, or two routes to Docker. An inbound route with host port 0 clashes with
// none.
func Clash(a, b Route) bool {
	if a.ToDocker != nil && b.ToDocker != nil {
		return true
	}

	if a.FromHost == nil || b.FromHost == nil || a.FromHost.ExternalPort == 0 ||
		a.FromHost.ExternalPort != b.FromHost.ExternalPort {
		return false
	}

	wildcard := func(ip string) bool { return ip == "" || ip == "0.0.0.0" || ip == "::" }

	return a.FromHost.ExternalIP == b.FromHost.ExternalIP || wildcard(a.FromHost.ExternalIP) ||
		wildcard(b.FromHost.ExternalIP)
}

func withPorts(name string, externalPort, internalPort uint16) string {
	if externalPort != 0 {
		return fmt.Sprintf("%s:%d:%d", name, externalPort, internalPort)
	}

	if internalPort != 0 {
		return fmt.Sprintf("%s:%d", name, internalPort)
	}

	return name
}

// ParseInboundRoute parses a route from the host, as [[external_ip:]external_port:]internal_port,
// with an IPv6 external_ip in brackets. A lone port listens on the same port on the host.
func ParseInboundRoute(s string) (Route, error) {
	invalid := fmt.Errorf(
		"%q isn't [[EXTERNAL_IP:]EXTERNAL_PORT:]INTERNAL_PORT, with an IPv6 EXTERNAL_IP in "+
			"brackets, as [::1]:8080:3000",
		s,
	)

	route := &FromHost{}
	ports := s

	if rest, ok := strings.CutPrefix(s, "["); ok {
		ip, after, ok := strings.Cut(rest, "]:")
		if !ok || !strings.Contains(ip, ":") {
			return Route{}, invalid
		}

		route.ExternalIP, ports = ip, after
	}

	parts := strings.Split(ports, ":")
	if len(parts) > 3 || (route.ExternalIP != "" && len(parts) != 2) {
		return Route{}, invalid
	}

	if len(parts) == 3 {
		route.ExternalIP, parts = parts[0], parts[1:]
	}

	var numbers []uint16

	for _, part := range parts {
		port, err := parsePort(part)
		if err != nil {
			return Route{}, invalid
		}

		numbers = append(numbers, port)
	}

	route.ExternalPort, route.InternalPort = numbers[0], numbers[len(numbers)-1]

	if route.InternalPort == 0 {
		return Route{}, invalid
	}

	if route.ExternalIP != "" {
		if _, err := netip.ParseAddr(route.ExternalIP); err != nil {
			return Route{}, fmt.Errorf("%q: %q isn't an IP address", s, route.ExternalIP)
		}
	}

	return Route{FromHost: route}, nil
}

// ParseOutboundRoute parses a route out of the namespace, as internet[:external_port],
// host[:[external_port:]internal_port] or docker:external_ip. host:15432:5432 takes
// localhost:5432 inside to the host's 15432.
func ParseOutboundRoute(s string) (Route, error) {
	name, options, hasOptions := strings.Cut(s, ":")
	if hasOptions && options == "" && name != "docker" {
		return Route{}, fmt.Errorf("%q: give a port after the colon, or leave the colon out", s)
	}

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
			return Route{}, fmt.Errorf("%q: docker needs an address, as docker:EXTERNAL_IP", s)
		}

		return Route{ToDocker: &ToDocker{ExternalIP: options}}, nil

	default:
		return Route{}, fmt.Errorf("%q: want internet, host or docker:EXTERNAL_IP", s)
	}
}

func parsePort(s string) (uint16, error) {
	port, err := strconv.ParseUint(s, 10, 16)
	if err != nil {
		return 0, fmt.Errorf("%q isn't a port", s)
	}

	return uint16(port), nil
}
