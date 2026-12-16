package api

import (
	"fmt"
	"net/netip"
)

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
