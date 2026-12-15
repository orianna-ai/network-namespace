package api

import (
	"errors"
	"fmt"
	"net/netip"
	"slices"
)

// Spec is what a namespace should be.
type Spec struct {
	// IngressRules are the host ports that reach ports inside.
	IngressRules []IngressRule `json:"ingress_rules"`

	// EgressRules are what commands inside may reach. With none, they reach nothing outside.
	EgressRules []EgressRule `json:"egress_rules"`

	// Docker, if set, serves DOCKER_HOST inside, with containers' ports kept to this namespace.
	Docker *Docker `json:"docker,omitempty"`

	// Subnet is the link between the namespace and its gateway, and MTU its MTU.
	Subnet string `json:"subnet,omitempty"`
	MTU    int    `json:"mtu,omitempty"`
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

	if s.IngressRules == nil {
		s.IngressRules = []IngressRule{}
	}

	if s.EgressRules == nil {
		s.EgressRules = []EgressRule{}
	}

	return s
}

// Validate reports what's wrong with the spec, if anything.
func (s Spec) Validate() error {
	var errs []error

	for _, rule := range s.IngressRules {
		if rule.Port == 0 {
			errs = append(errs, fmt.Errorf("ingress rule %+v has no port", rule))
		}

		if rule.HostAddress != "" {
			if _, err := netip.ParseAddr(rule.HostAddress); err != nil {
				errs = append(errs, fmt.Errorf("ingress rule %+v: %w", rule, err))
			}
		}
	}

	for _, rule := range s.EgressRules {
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

// AllowsEgress reports whether an egress rule allows `to`.
func (s Spec) AllowsEgress(to string) bool {
	return slices.ContainsFunc(s.EgressRules, func(rule EgressRule) bool { return rule.To == to })
}

// AllowEgress adds an egress rule to `to`, if there isn't one.
func (s *Spec) AllowEgress(to string) {
	if !s.AllowsEgress(to) {
		s.EgressRules = append(s.EgressRules, EgressRule{To: to})
	}
}

// DenyEgress removes the egress rules to `to`.
func (s *Spec) DenyEgress(to string) {
	s.EgressRules = slices.DeleteFunc(s.EgressRules, func(rule EgressRule) bool { return rule.To == to })
}
