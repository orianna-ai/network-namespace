package api

import (
	"errors"
	"fmt"
	"io"
	"os"
)

// ReadSpec reads the spec of the namespace `name` from a namespace as JSON in the file at `path`,
// or in `stdin` if `path` is -. The JSON's name, if it has one, must be `name`, its status is
// ignored, and routes given twice are kept once.
func ReadSpec(path, name string, stdin io.Reader) (NamespaceSpec, error) {
	namespace, err := readNamespace(path, stdin)
	if err != nil {
		return NamespaceSpec{}, err
	}

	if namespace.Name != "" && namespace.Name != name {
		return NamespaceSpec{}, fmt.Errorf("%s describes %s, not %s", path, namespace.Name, name)
	}

	return namespace.WithoutDuplicates(), nil
}

// readNamespace reads a namespace as JSON from the file at `path`, or from `stdin` if `path` is -.
func readNamespace(path string, stdin io.Reader) (Namespace, error) {
	r, source := stdin, "stdin"

	if path != "-" {
		file, err := os.Open(path)
		if err != nil {
			return Namespace{}, err
		}
		defer file.Close()

		r, source = file, path
	}

	var namespace Namespace

	err := Decode(r, &namespace)
	if errors.Is(err, ErrEmpty) {
		return Namespace{}, fmt.Errorf("%s is empty", source)
	}

	if err != nil {
		return Namespace{}, fmt.Errorf("%s: %w", source, err)
	}

	return namespace, nil
}
