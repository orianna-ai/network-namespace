package api

import "fmt"

// EgressRule allows commands inside to reach one kind of destination. Exactly one field is set,
// and each kind has its own type, so a kind can take options of its own later, such as ports on
// the host or domains on the internet.
type EgressRule struct {
	// Internet allows public addresses and the host's DNS resolvers.
	Internet *InternetEgressRule `json:"internet,omitempty"`

	// Host allows the host's localhost.
	Host *HostEgressRule `json:"host,omitempty"`
}

// InternetEgressRule allows public addresses and the host's DNS resolvers.
type InternetEgressRule struct{}

// HostEgressRule allows the host's localhost.
type HostEgressRule struct{}

// The kinds of egress rule, by name.
const (
	Internet = "internet"
	Host     = "host"
)

// ParseEgressRule parses an egress rule from the name of its kind, with no options.
func ParseEgressRule(kind string) (EgressRule, error) {
	switch kind {
	case Internet:
		return EgressRule{Internet: &InternetEgressRule{}}, nil
	case Host:
		return EgressRule{Host: &HostEgressRule{}}, nil
	default:
		return EgressRule{}, fmt.Errorf("egress to %q: want %q or %q", kind, Internet, Host)
	}
}

// Kind is the name of the rule's kind, or "" if it has none or several.
func (r EgressRule) Kind() string {
	var kinds []string

	if r.Internet != nil {
		kinds = append(kinds, Internet)
	}

	if r.Host != nil {
		kinds = append(kinds, Host)
	}

	if len(kinds) != 1 {
		return ""
	}

	return kinds[0]
}
