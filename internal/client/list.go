//go:build linux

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

// Listed is a namespace List found: the namespace, or why it couldn't be read.
type Listed struct {
	// Name names the namespace.
	Name string

	// Namespace is the namespace, if Err is nil.
	Namespace api.Namespace

	// Err is why the namespace couldn't be read.
	Err error
}

// MarshalJSON is the namespace as get prints it, or its name and why it couldn't be read.
func (l Listed) MarshalJSON() ([]byte, error) {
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
func List(ctx context.Context, root string) ([]Listed, error) {
	entries, err := os.ReadDir(paths.NamespacesDir(root))
	if errors.Is(err, os.ErrNotExist) {
		return []Listed{}, nil
	}

	if err != nil {
		return nil, err
	}

	var (
		mu     sync.Mutex
		wg     sync.WaitGroup
		listed = []Listed{}
	)

	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}

		name := entry.Name()
		if api.ValidateName(name) != nil {
			continue
		}

		if _, err := os.Lstat(paths.APISocket(root, name)); errors.Is(err, os.ErrNotExist) {
			continue
		}

		wg.Go(func() {
			namespace, err := New(root, name).Get(ctx)
			if errors.Is(err, ErrNotRunning) {
				removeStale(ctx, root, name)
				return
			}

			mu.Lock()

			listed = append(listed, Listed{Name: name, Namespace: namespace, Err: err})
			mu.Unlock()
		})
	}

	wg.Wait()

	slices.SortFunc(listed, func(a, b Listed) int { return strings.Compare(a.Name, b.Name) })

	return listed, nil
}

// removeStale removes the sockets of a namespace that isn't running, unless create or replace is
// starting it.
func removeStale(ctx context.Context, root, name string) {
	lock, err := namespaceLock(root, name)
	if err != nil {
		return
	}

	locked, err := lock.TryLock()
	defer lock.Close()

	if err != nil || !locked {
		return
	}

	if _, err := New(root, name).Get(ctx); errors.Is(err, ErrNotRunning) {
		_ = os.Remove(paths.APISocket(root, name))
		_ = os.Remove(paths.ExecSocket(root, name))
	}
}
