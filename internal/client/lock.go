//go:build linux

package client

import (
	"fmt"
	"os"

	"github.com/gofrs/flock"

	"github.com/orianna-ai/network-namespace/internal/paths"
)

// Lock takes the namespace's lock, waiting for it if it's taken, and returns the function that
// lets it go. create holds it while it checks whether the namespace is running and starts it.
func Lock(root, name string) (func(), error) {
	lock, err := namespaceLock(root, name)
	if err != nil {
		return nil, err
	}

	if err := lock.Lock(); err != nil {
		return nil, fmt.Errorf("lock %s: %w", lock.Path(), err)
	}

	return func() { lock.Close() }, nil
}

// namespaceLock is the namespace's lock file, in its folder.
func namespaceLock(root, name string) (*flock.Flock, error) {
	if err := os.MkdirAll(paths.NamespaceDir(root, name), 0o700); err != nil {
		return nil, err
	}

	return flock.New(paths.NamespaceLock(root, name)), nil
}
