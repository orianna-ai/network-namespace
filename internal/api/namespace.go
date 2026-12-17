// Package api is what the CLI, client and daemon share: a namespace as JSON (its spec and status),
// its routes and their command-line form, exec's messages, the exit codes and the version.
package api

import (
	"fmt"
	"regexp"
)

// Namespace is a network namespace.
type Namespace struct {
	// Name names the namespace on this host.
	Name string `json:"name"`

	// NamespaceSpec is what the namespace should be: its routes as they were given, with nothing
	// the namespace picked for them, which Status.Routes shows. Its fields are the namespace's in
	// JSON.
	NamespaceSpec

	// Status is what the namespace is, while it runs. A spec read from JSON ignores it.
	Status *NamespaceStatus `json:"status,omitempty"`
}

// validName matches a name: a letter or digit, then up to 62 letters, digits, '.', '_' and '-'.
var validName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,62}$`)

// ValidateName reports whether `name` can name a namespace. A name is also its folder's name, so
// it can't hold a '/' or start with '.'.
func ValidateName(name string) error {
	if !validName.MatchString(name) {
		return fmt.Errorf(
			"%q isn't a name: use up to 63 letters, digits, '.', '_' and '-', "+
				"starting with a letter or digit",
			name,
		)
	}

	return nil
}
