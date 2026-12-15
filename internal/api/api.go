// Package api is the network namespace resource: what a namespace should be, its spec, and what it
// is, its status.
package api

import (
	"errors"
	"fmt"
	"net/netip"
	"slices"
)

// NetworkNamespace is a network namespace.
type NetworkNamespace struct {
	// Name names the namespace on this host.
	Name string `json:"name"`

	// Spec is what the namespace should be. Update changes its ingress and egress; the rest is
	// fixed when the namespace is created.
	Spec Spec `json:"spec"`

	// Status is what the namespace is, while it runs. Update ignores it.
	Status *Status `json:"status,omitempty"`
}

// Spec is what a namespace should be.
type Spec struct {
	// Ingress are the host ports that reach ports inside.
	Ingress []IngressRule `json:"ingress"`

	// Egress are what commands inside may reach. With none, they reach nothing outside.
	Egress []EgressRule `json:"egress"`

	// Docker, if set, serves DOCKER_HOST inside, with containers' ports kept to this namespace.
	Docker *Docker `json:"docker,omitempty"`

	// Subnet is the link between the namespace and its gateway, and MTU its MTU.
	Subnet string `json:"subnet,omitempty"`
	MTU    int    `json:"mtu,omitempty"`
}

// IngressRule carries a host port to a port on localhost inside.
type IngressRule struct {
	// HostAddress is the host address to listen on, every one if empty.
	HostAddress string `json:"host_address,omitempty"`

	// HostPort is the host port to listen on, a free one if 0.
	HostPort uint16 `json:"host_port,omitempty"`

	// Port is the port inside.
	Port uint16 `json:"port"`
}

// EgressRule allows commands inside to reach a destination.
type EgressRule struct {
	// To is "internet", public addresses and the host's DNS resolvers, or "host", the host's
	// localhost.
	To string `json:"to"`
}

// The destinations egress rules can allow.
const (
	Internet = "internet"
	Host     = "host"
)

// Docker serves DOCKER_HOST inside.
type Docker struct {
	// Address is the namespace's own address on the host, where its containers publish ports.
	Address string `json:"address"`

	// Upstream is the Docker daemon, 127.0.0.1:2375 if empty.
	Upstream string `json:"upstream,omitempty"`
}

// Status is what a running namespace is.
type Status struct {
	// Pid is the namespace's pid 1, in the host's pid namespace.
	Pid int `json:"pid"`

	// Address is the namespace's address, and Gateway the address that reaches the host.
	Address string `json:"address"`
	Gateway string `json:"gateway"`

	// Ingress are the ingress rules as they listen, with the host ports they were given.
	Ingress []IngressRule `json:"ingress"`

	// Listening are the ports commands inside listen on.
	Listening []uint16 `json:"listening"`
}

// Defaults for a spec's fixed fields.
const (
	DefaultSubnet         = "192.168.127.0/24"
	DefaultMTU            = 65520
	DefaultDockerUpstream = "127.0.0.1:2375"
)

// WithDefaults fills in the spec's fixed fields that are empty.
func (s Spec) WithDefaults() Spec {
	if s.Subnet == "" {
		s.Subnet = DefaultSubnet
	}

	if s.MTU == 0 {
		s.MTU = DefaultMTU
	}

	if s.Docker != nil && s.Docker.Upstream == "" {
		docker := *s.Docker
		docker.Upstream = DefaultDockerUpstream
		s.Docker = &docker
	}

	if s.Ingress == nil {
		s.Ingress = []IngressRule{}
	}

	if s.Egress == nil {
		s.Egress = []EgressRule{}
	}

	return s
}

// Validate reports what's wrong with the spec, if anything.
func (s Spec) Validate() error {
	var errs []error

	for _, rule := range s.Ingress {
		if rule.Port == 0 {
			errs = append(errs, fmt.Errorf("ingress rule %+v has no port", rule))
		}

		if rule.HostAddress != "" {
			if _, err := netip.ParseAddr(rule.HostAddress); err != nil {
				errs = append(errs, fmt.Errorf("ingress rule %+v: %w", rule, err))
			}
		}
	}

	for _, rule := range s.Egress {
		if rule.To != Internet && rule.To != Host {
			errs = append(errs, fmt.Errorf("egress rule to %q: want %q or %q", rule.To, Internet, Host))
		}
	}

	if s.Docker != nil {
		if _, err := netip.ParseAddr(s.Docker.Address); err != nil {
			errs = append(errs, fmt.Errorf("docker address: %w", err))
		}
	}

	if s.Subnet != "" {
		subnet, err := netip.ParsePrefix(s.Subnet)
		if err != nil || !subnet.Addr().Is4() || subnet.Bits() > 29 {
			errs = append(errs, fmt.Errorf("subnet %q isn't an IPv4 subnet of at least 8 addresses", s.Subnet))
		}
	}

	return errors.Join(errs...)
}

// Allows reports whether an egress rule allows `to`.
func (s Spec) Allows(to string) bool {
	return slices.ContainsFunc(s.Egress, func(rule EgressRule) bool { return rule.To == to })
}
