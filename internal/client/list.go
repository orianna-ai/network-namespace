//go:build linux || darwin

package client

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"slices"
	"strings"
	"sync"

	"github.com/orianna-ai/network-namespace/internal/api"
	"github.com/orianna-ai/network-namespace/internal/paths"
)

// ListEntry is a namespace List found: the namespace, or why it couldn't be read.
type ListEntry struct {
	// Name names the namespace.
	Name string

	// Namespace is the namespace, if Err is nil.
	Namespace api.Namespace

	// Err is why the namespace couldn't be read.
	Err error
}

// MarshalJSON is the namespace as get prints it, or its name and why it couldn't be read.
func (l ListEntry) MarshalJSON() ([]byte, error) {
	if l.Err == nil {
		return json.Marshal(l.Namespace)
	}

	return json.Marshal(struct {
		Name  string `json:"name"`
		Error string `json:"error"`
	}{l.Name, l.Err.Error()})
}

// List lists the namespaces running in `root`, by name, and removes the sockets of ones that
// aren't. A namespace that can't be read is listed with the error.
func List(ctx context.Context, root paths.Root) ([]ListEntry, error) {
	entries, err := os.ReadDir(root.Namespaces())
	if errors.Is(err, os.ErrNotExist) {
		return []ListEntry{}, nil
	}

	if err != nil {
		return nil, err
	}

	var (
		mu     sync.Mutex
		wg     sync.WaitGroup
		listed = []ListEntry{}
	)

	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}

		name := entry.Name()
		if api.ValidateName(name) != nil {
			continue
		}

		if _, err := os.Lstat(root.Namespace(name).APISocket()); errors.Is(err, os.ErrNotExist) {
			continue
		}

		wg.Go(func() {
			namespace, err := New(root, name).Get(ctx)
			if errors.Is(err, errNotRunning) {
				removeStale(ctx, root, name)
				return
			}

			mu.Lock()

			listed = append(listed, ListEntry{Name: name, Namespace: namespace, Err: err})
			mu.Unlock()
		})
	}

	wg.Wait()

	slices.SortFunc(listed, func(a, b ListEntry) int { return strings.Compare(a.Name, b.Name) })

	return listed, nil
}

// removeStale removes the sockets of a namespace that isn't running, unless create is
// starting it.
func removeStale(ctx context.Context, root paths.Root, name string) {
	dir := root.Namespace(name)

	lock, err := namespaceLock(dir)
	if err != nil {
		return
	}

	locked, err := lock.TryLock()
	defer lock.Close()

	if err != nil || !locked {
		return
	}

	if _, err := New(root, name).Get(ctx); errors.Is(err, errNotRunning) {
		_ = os.Remove(dir.APISocket())
		_ = os.Remove(dir.ExecSocket())
	}
}
