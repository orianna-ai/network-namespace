//go:build linux || darwin

package client

import (
	"fmt"
	"os"

	"github.com/gofrs/flock"

	"github.com/orianna-ai/network-namespace/internal/paths"
)

// lock takes the namespace's lock, waiting for it if it's taken, and returns the function that
// lets it go. create and replace hold it while they check whether the namespace is running and
// start it, and delete while it removes the namespace's folder. A lock taken on a file delete
// removed meanwhile is let go and taken again, on the new file.
func lock(root, name string) (func(), error) {
	for {
		lock, err := namespaceLock(root, name)
		if err != nil {
			return nil, err
		}

		if err := lock.Lock(); err != nil {
			return nil, fmt.Errorf("lock %s: %w", lock.Path(), err)
		}

		held, err := lock.Stat()
		if err != nil {
			lock.Close()
			return nil, err
		}

		if onDisk, err := os.Stat(lock.Path()); err == nil && os.SameFile(held, onDisk) {
			return func() { lock.Close() }, nil
		}

		lock.Close()
	}
}

// namespaceLock is the namespace's lock file, in its folder.
func namespaceLock(root, name string) (*flock.Flock, error) {
	if err := os.MkdirAll(paths.NamespaceDir(root, name), 0o700); err != nil {
		return nil, err
	}

	return flock.New(paths.LockFile(root, name)), nil
}
