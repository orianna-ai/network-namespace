// Package api is the network namespace resource: what a namespace should be, its spec, and what
// it is, its status.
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

	// NamespaceSpec is what the namespace should be. Its fields are the namespace's in JSON.
	NamespaceSpec

	// Status is what the namespace is, while it runs. A spec read from JSON ignores it.
	Status *NamespaceStatus `json:"status,omitempty"`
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
