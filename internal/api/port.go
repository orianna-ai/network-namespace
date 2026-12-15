package api

import (
	"fmt"
	"strconv"
	"strings"
)

// Port pairs a port inside the namespace, its internal port, with one outside it, its external
// port. Ingress carries the external port to the internal one; egress carries the internal port to
// the external one.
type Port struct {
	// InternalPort is the port inside the namespace.
	InternalPort uint16 `json:"internal_port"`

	// ExternalPort is the port outside. With ingress, 0 listens on a free one; with egress, 0 is
	// the same as InternalPort.
	ExternalPort uint16 `json:"external_port,omitempty"`

	// ExternalIP is the address ingress listens on outside, every one if empty.
	ExternalIP string `json:"external_ip,omitempty"`
}

// ParsePort parses a port, [[external_ip:]external_port:]internal_port. A lone port is both the
// internal and the external port.
func ParsePort(s string) (Port, error) {
	invalid := fmt.Errorf("%q isn't [[external_ip:]external_port:]internal_port", s)

	parts := strings.Split(s, ":")
	if len(parts) > 3 {
		return Port{}, invalid
	}

	var ports []uint16

	for _, part := range parts[max(len(parts)-2, 0):] {
		port, err := strconv.ParseUint(part, 10, 16)
		if err != nil {
			return Port{}, invalid
		}

		ports = append(ports, uint16(port))
	}

	port := Port{ExternalPort: ports[0], InternalPort: ports[len(ports)-1]}
	if len(parts) == 3 {
		port.ExternalIP = parts[0]
	}

	if port.InternalPort == 0 {
		return Port{}, invalid
	}

	return port, nil
}
