//go:build linux

package daemon

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"

	"github.com/google/renameio/v2"

	"github.com/orianna-ai/network-namespace/internal/api"
	"github.com/orianna-ai/network-namespace/internal/paths"
)

// writeForwards writes `forwards`, the host ports a namespace's from_host routes listen on, to
// `path`, its forwards file. It replaces the file in one step, so a reader never sees half of it.
func writeForwards(path string, forwards []api.FromHost) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}

	data, err := json.Marshal(forwards)
	if err != nil {
		return err
	}

	return writeFile(path, data, 0o600)
}

// writeFile replaces the file at a path with data in one step. Tests swap it to fail.
var writeFile = func(path string, data []byte, perm os.FileMode) error {
	return renameio.WriteFile(path, data, perm)
}

// readForwards reads the host ports a namespace's from_host routes listen on from `path`, its
// forwards file. A namespace without one forwards none.
func readForwards(path string) ([]api.FromHost, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}

	if err != nil {
		return nil, err
	}

	var forwards []api.FromHost

	return forwards, json.Unmarshal(data, &forwards)
}

// forwardedByOther reports whether a namespace in `root` other than `self` forwards the host's
// `port` on 127.0.0.1, which a route to the host would reach. It reads their forwards files each
// time, so it sees a port as soon as its namespace has written it.
func forwardedByOther(root paths.RootDir, self string, port uint16) (bool, error) {
	entries, err := os.ReadDir(root.Namespaces())
	if err != nil {
		return false, err
	}

	for _, entry := range entries {
		if !entry.IsDir() || entry.Name() == self {
			continue
		}

		forwards, err := readForwards(root.Namespace(entry.Name()).ForwardsFile())
		if err != nil {
			return false, err
		}

		if slices.ContainsFunc(forwards, func(f api.FromHost) bool {
			return onLocalhost(f, port)
		}) {
			return true, nil
		}
	}

	return false, nil
}

// onLocalhost reports whether `forward` listens on the host's `port` at 127.0.0.1, itself or
// through a wildcard address.
func onLocalhost(forward api.FromHost, port uint16) bool {
	address := forward.HostAddress()

	return address.Port() == port &&
		(address.Addr() == api.Localhost || address.Addr().IsUnspecified())
}
