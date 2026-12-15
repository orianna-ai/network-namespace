package api

import (
	"fmt"
	"strconv"
	"strings"
)

// IngressRule carries a host port to a port on localhost inside.
type IngressRule struct {
	// HostAddress is the host address to listen on, every one if empty.
	HostAddress string `json:"host_address,omitempty"`

	// HostPort is the host port to listen on, a free one if 0.
	HostPort uint16 `json:"host_port,omitempty"`

	// Port is the port inside.
	Port uint16 `json:"port"`
}

// ParseIngressRule parses an ingress rule, [[host_address:]host_port:]port. A lone port is carried from
// the same host port.
func ParseIngressRule(s string) (IngressRule, error) {
	invalid := fmt.Errorf("%q isn't [[host_address:]host_port:]port", s)

	parts := strings.Split(s, ":")
	if len(parts) > 3 {
		return IngressRule{}, invalid
	}

	var ports []uint16

	for _, part := range parts[max(len(parts)-2, 0):] {
		port, err := strconv.ParseUint(part, 10, 16)
		if err != nil {
			return IngressRule{}, invalid
		}

		ports = append(ports, uint16(port))
	}

	rule := IngressRule{HostPort: ports[0], Port: ports[len(ports)-1]}
	if len(parts) == 3 {
		rule.HostAddress = parts[0]
	}

	if rule.Port == 0 {
		return IngressRule{}, invalid
	}

	return rule, nil
}
