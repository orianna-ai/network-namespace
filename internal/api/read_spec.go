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
		return NamespaceSpec{}, fmt.Errorf("%s describes %s, not %s", source(path), namespace.Name,
			name)
	}

	return namespace.WithoutDuplicates(), nil
}

// source names where `path` is read from, for errors: the file, or stdin if `path` is -.
func source(path string) string {
	if path == "-" {
		return "stdin"
	}

	return path
}

// readNamespace reads a namespace as JSON from the file at `path`, or from `stdin` if `path` is -.
func readNamespace(path string, stdin io.Reader) (Namespace, error) {
	r := stdin

	if path != "-" {
		file, err := os.Open(path)
		if err != nil {
			return Namespace{}, err
		}
		defer file.Close()

		r = file
	}

	var namespace Namespace

	err := Decode(r, &namespace)
	if errors.Is(err, ErrEmpty) {
		return Namespace{}, fmt.Errorf("%s is empty", source(path))
	}

	if err != nil {
		return Namespace{}, fmt.Errorf("%s: %w", source(path), err)
	}

	return namespace, nil
}
