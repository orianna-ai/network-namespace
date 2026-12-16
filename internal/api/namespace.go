// Package api is the network namespace resource: what a namespace should be, its spec, and what it
// is, its status.
package api

import (
	"bytes"
	"encoding/json"
	"errors"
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

// ErrEmpty is returned when there's no JSON to decode.
var ErrEmpty = errors.New("empty")

// DecodeNamespace decodes a namespace from JSON. See [Decode].
func DecodeNamespace(r io.Reader) (Namespace, error) {
	var namespace Namespace
	return namespace, Decode(r, &namespace)
}

// DecodeSpec decodes a spec from JSON. See [Decode].
func DecodeSpec(r io.Reader) (Spec, error) {
	var spec Spec
	return spec, Decode(r, &spec)
}

// Decode decodes one JSON object from `r` into `v`. It refuses fields `v` doesn't have, null, and
// anything after the object, and returns [ErrEmpty] if `r` has no JSON in it.
func Decode(r io.Reader, v any) error {
	decoder := json.NewDecoder(r)

	var raw json.RawMessage
	if err := decoder.Decode(&raw); errors.Is(err, io.EOF) {
		return ErrEmpty
	} else if err != nil {
		return err
	}

	if bytes.Equal(raw, []byte("null")) {
		return errors.New("null isn't an object")
	}

	if _, err := decoder.Token(); err == nil {
		return errors.New("more after the JSON object: give one object")
	} else if !errors.Is(err, io.EOF) {
		return fmt.Errorf("more after the JSON object: %w", err)
	}

	strict := json.NewDecoder(bytes.NewReader(raw))
	strict.DisallowUnknownFields()

	return strict.Decode(v)
}
