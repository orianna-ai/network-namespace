package api

import (
	"fmt"
)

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
