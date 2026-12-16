package cmd

import (
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/orianna-ai/network-namespace/internal/api"
)

// readSpec reads the spec of the namespace `name` from a namespace as JSON in the file at `path`,
// or in `stdin` if `path` is -. The JSON's name, if it has one, must be `name`, its status is
// ignored, and routes given twice are kept once.
func readSpec(path, name string, stdin io.Reader) (api.NamespaceSpec, error) {
	namespace, err := readNamespace(path, stdin)
	if err != nil {
		return api.NamespaceSpec{}, err
	}

	if namespace.Name != "" && namespace.Name != name {
		return api.NamespaceSpec{}, fmt.Errorf("%s describes %s, not %s", source(path),
			namespace.Name, name)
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
func readNamespace(path string, stdin io.Reader) (api.Namespace, error) {
	r := stdin

	if path != "-" {
		file, err := os.Open(path)
		if err != nil {
			return api.Namespace{}, err
		}
		defer file.Close()

		r = file
	}

	var namespace api.Namespace

	err := api.Decode(r, &namespace)
	if errors.Is(err, api.ErrEmpty) {
		return api.Namespace{}, fmt.Errorf("%s is empty", source(path))
	}

	if err != nil {
		return api.Namespace{}, fmt.Errorf("%s: %w", source(path), err)
	}

	return namespace, nil
}
