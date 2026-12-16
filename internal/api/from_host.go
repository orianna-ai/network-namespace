package api

import (
	"fmt"
	"net/netip"
)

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
