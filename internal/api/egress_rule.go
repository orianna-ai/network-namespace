package api

import (
	"slices"
	"strings"
)

// EgressRule allows commands inside to reach peers outside. A connection goes through when a rule
// allows both its peer and its port.
type EgressRule struct {
	// To are the peers the rule allows.
	To []Peer `json:"to"`

	// Ports are the internal ports the rule allows, and the external ports they reach, every port
	// unchanged if empty.
	Ports []Port `json:"ports,omitempty"`
}

// ParseEgressRule parses an egress rule to one peer, as its kind, optionally with one port:
// kind[:[external_port:]internal_port], such as host or host:15432:5432. A peer with an option,
// such as docker=127.0.0.2, takes no port.
func ParseEgressRule(s string) (EgressRule, error) {
	kind, ports, hasPorts := strings.Cut(s, ":")
	if strings.Contains(kind, "=") {
		kind, ports, hasPorts = s, "", false
	}

	peer, err := ParsePeer(kind)
	if err != nil {
		return EgressRule{}, err
	}

	rule := EgressRule{To: []Peer{peer}}

	if hasPorts {
		port, err := ParsePort(ports)
		if err != nil {
			return EgressRule{}, err
		}

		rule.Ports = []Port{port}
	}

	return rule, nil
}

// HasPeer reports whether the rule allows a peer of the kind `kind`.
func (r EgressRule) HasPeer(kind string) bool {
	return slices.ContainsFunc(r.To, func(peer Peer) bool { return peer.Kind() == kind })
}
