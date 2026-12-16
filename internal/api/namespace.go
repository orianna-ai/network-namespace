// Package api is the network namespace resource: what a namespace should be, its spec, and what it
// is, its status.
package api

import (
	"encoding/json"
	"fmt"
	"io"
	"regexp"
)

// Namespace is a network namespace.
type Namespace struct {
	// Name names the namespace on this host.
	Name string `json:"name"`

	// Spec is what the namespace should be. Configuring a running namespace changes its routes; the
	// rest is fixed when the namespace is created.
	Spec Spec `json:"spec"`

	// Status is what the namespace is, while it runs. Configuring a namespace ignores it.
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

// DecodeNamespace decodes a namespace from JSON, refusing fields it doesn't know.
func DecodeNamespace(r io.Reader) (Namespace, error) {
	var namespace Namespace

	decoder := json.NewDecoder(r)
	decoder.DisallowUnknownFields()

	if err := decoder.Decode(&namespace); err != nil {
		return Namespace{}, err
	}

	return namespace, nil
}
