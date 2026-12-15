package api

import (
	"errors"
	"fmt"
	"net/netip"
	"reflect"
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

	for i, rule := range s.IngressRules {
		if len(rule.Ports) == 0 {
			errs = append(errs, fmt.Errorf("ingress rule %d has no ports", i))
		}

		for _, mapping := range rule.Ports {
			if mapping.InternalPort == 0 {
				errs = append(errs, fmt.Errorf("ingress rule %d: %+v has no internal_port", i, mapping))
			}

			if mapping.ExternalIP != "" {
				if _, err := netip.ParseAddr(mapping.ExternalIP); err != nil {
					errs = append(errs, fmt.Errorf("ingress rule %d: %w", i, err))
				}
			}
		}
	}

	for i, rule := range s.EgressRules {
		if len(rule.To) == 0 {
			errs = append(errs, fmt.Errorf("egress rule %d has no peers in to", i))
		}

		for j, peer := range rule.To {
			if peer.Kind() == "" {
				errs = append(errs, fmt.Errorf("egress rule %d, peer %d: set exactly one of %q or %q", i, j, Internet, Host))
			}
		}

		for _, mapping := range rule.Ports {
			switch {
			case mapping.InternalPort == 0:
				errs = append(errs, fmt.Errorf("egress rule %d: %+v has no internal_port", i, mapping))
			case mapping.ExternalIP != "":
				errs = append(errs, fmt.Errorf("egress rule %d: egress ports take no external_ip", i))
			case mapping.ExternalPort != 0 && mapping.ExternalPort != mapping.InternalPort && rule.HasPeer(Internet):
				errs = append(errs, fmt.Errorf("egress rule %d: only egress to %q can map a port to another", i, Host))
			}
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

// AllowsEgress reports whether an egress rule allows a peer of the kind `kind`, on some port.
func (s Spec) AllowsEgress(kind string) bool {
	return slices.ContainsFunc(s.EgressRules, func(rule EgressRule) bool { return rule.HasPeer(kind) })
}

// AllowEgress adds `rule`, unless the spec has it.
func (s *Spec) AllowEgress(rule EgressRule) {
	if !slices.ContainsFunc(s.EgressRules, func(existing EgressRule) bool { return reflect.DeepEqual(existing, rule) }) {
		s.EgressRules = append(s.EgressRules, rule)
	}
}

// DenyEgress removes peers of the kind `kind` from every egress rule, and the rules left with none.
func (s *Spec) DenyEgress(kind string) {
	var kept []EgressRule

	for _, rule := range s.EgressRules {
		rule.To = slices.DeleteFunc(slices.Clone(rule.To), func(peer Peer) bool { return peer.Kind() == kind })
		if len(rule.To) > 0 {
			kept = append(kept, rule)
		}
	}

	s.EgressRules = kept
}
