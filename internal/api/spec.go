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

	// Subnet is the IPv4 subnet of the link between the namespace and its gateway, 192.168.127.0/24
	// if empty. The gateway takes its first host address, the namespace the second, and the
	// localhost fallback the third.
	Subnet string `json:"subnet,omitempty"`

	// MTU is the largest packet, in bytes, the link between the namespace and its gateway carries,
	// 65520 if 0. The link never leaves the host, so a large MTU costs nothing and lets TCP send
	// bigger segments, which means fewer packets for the network stack to copy.
	MTU int `json:"mtu,omitempty"`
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

	if s.IngressRules == nil {
		s.IngressRules = []IngressRule{}
	}

	if s.EgressRules == nil {
		s.EgressRules = []EgressRule{}
	}

	s.EgressRules = slices.Clone(s.EgressRules)
	for i, rule := range s.EgressRules {
		rule.To = slices.Clone(rule.To)
		for j, peer := range rule.To {
			if peer.Docker != nil && peer.Docker.Upstream == "" {
				docker := *peer.Docker
				docker.Upstream = DefaultDockerUpstream
				rule.To[j].Docker = &docker
			}
		}
		s.EgressRules[i] = rule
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

	dockers := 0

	for i, rule := range s.EgressRules {
		if len(rule.To) == 0 {
			errs = append(errs, fmt.Errorf("egress rule %d has no peers in to", i))
		}

		for j, peer := range rule.To {
			if peer.Kind() == "" {
				errs = append(errs, fmt.Errorf("egress rule %d, peer %d: set exactly one of %q, %q or %q", i, j, Internet, Host, Docker))
			}

			if peer.Docker != nil {
				if _, err := netip.ParseAddr(peer.Docker.Address); err != nil {
					errs = append(errs, fmt.Errorf("egress rule %d: docker address: %w", i, err))
				}
			}
		}

		if rule.HasPeer(Docker) {
			dockers++

			if len(rule.To) > 1 {
				errs = append(errs, fmt.Errorf("egress rule %d: a docker peer takes no other peers in its rule", i))
			}

			if len(rule.Ports) > 1 || (len(rule.Ports) == 1 && (rule.Ports[0].ExternalPort != 0 || rule.Ports[0].ExternalIP != "")) {
				errs = append(errs, fmt.Errorf("egress rule %d: a docker rule takes at most one port, an internal_port", i))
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

	if dockers > 1 {
		errs = append(errs, fmt.Errorf("%d egress rules to docker: allow at most one", dockers))
	}

	if s.Subnet != "" {
		subnet, err := netip.ParsePrefix(s.Subnet)
		if err != nil || !subnet.Addr().Is4() || subnet.Bits() > 29 {
			errs = append(errs, fmt.Errorf("subnet %q isn't an IPv4 subnet of at least 8 addresses", s.Subnet))
		}
	}

	return errors.Join(errs...)
}

// HasEgressTo reports whether an egress rule allows a peer of the kind `kind`, on any port.
func (s Spec) HasEgressTo(kind string) bool {
	return slices.ContainsFunc(s.EgressRules, func(rule EgressRule) bool { return rule.HasPeer(kind) })
}

// AddEgressRule adds `rule`, unless the spec has it.
func (s *Spec) AddEgressRule(rule EgressRule) {
	if !slices.ContainsFunc(s.EgressRules, func(existing EgressRule) bool { return reflect.DeepEqual(existing, rule) }) {
		s.EgressRules = append(s.EgressRules, rule)
	}
}

// RemoveEgressTo removes peers of the kind `kind` from every egress rule, and the rules left with none.
func (s *Spec) RemoveEgressTo(kind string) {
	var kept []EgressRule

	for _, rule := range s.EgressRules {
		rule.To = slices.DeleteFunc(slices.Clone(rule.To), func(peer Peer) bool { return peer.Kind() == kind })
		if len(rule.To) > 0 {
			kept = append(kept, rule)
		}
	}

	s.EgressRules = kept
}

// DefaultDockerPort is where a docker peer serves the Docker API inside, unless its rule names a
// port.
const DefaultDockerPort = 2375

// DockerPeer is the spec's docker peer, if any, and the port inside that serves it.
func (s Spec) DockerPeer() (*DockerPeer, uint16) {
	for _, rule := range s.EgressRules {
		for _, peer := range rule.To {
			if peer.Docker != nil {
				if len(rule.Ports) == 1 {
					return peer.Docker, rule.Ports[0].InternalPort
				}

				return peer.Docker, DefaultDockerPort
			}
		}
	}

	return nil, 0
}
