// Package api is the network namespace resource: what a namespace should be, its spec, and what it
// is, its status.
package api

import (
	"errors"
	"fmt"
	"strings"
	"unicode"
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

// ValidateName reports whether `name` can name a namespace: any string that isn't empty and has
// no control characters.
func ValidateName(name string) error {
	if name == "" {
		return errors.New("a name can't be empty")
	}

	if strings.ContainsFunc(name, unicode.IsControl) {
		return fmt.Errorf("%q isn't a name: a name can't have control characters", name)
	}

	return nil
}
