// Package api is the network namespace resource: what a namespace should be, its spec, and what it
// is, its status.
package api

import (
	"encoding/json"
	"fmt"
	"io"
	"regexp"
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

var validName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,62}$`)

// ValidateName reports whether `name` can name a namespace.
func ValidateName(name string) error {
	if !validName.MatchString(name) {
		return fmt.Errorf("%q isn't a name: use up to 63 letters, digits, '.', '_' and '-'", name)
	}

	return nil
}

// DecodeNetworkNamespace decodes a namespace from JSON, refusing fields it doesn't know.
func DecodeNetworkNamespace(r io.Reader) (NetworkNamespace, error) {
	var namespace NetworkNamespace

	decoder := json.NewDecoder(r)
	decoder.DisallowUnknownFields()

	if err := decoder.Decode(&namespace); err != nil {
		return NetworkNamespace{}, err
	}

	return namespace, nil
}
