package unixsocket

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
)

// maxPath is the longest socket path macOS takes.
const maxPath = 103

// throughFolder calls `f` with a path to `path` short enough for macOS: `path` itself if it's
// short, or else the same name in a link to its folder in /tmp.
func throughFolder(path string, f func(short string) error) error {
	if len(path) <= maxPath {
		return f(path)
	}

	link, err := folderLink(filepath.Dir(path))
	if err != nil {
		return &net.OpError{Op: "link", Net: "unix", Err: fmt.Errorf("%s: %w", path, err)}
	}

	return f(filepath.Join(link, filepath.Base(path)))
}

// folderLink returns a short link in /tmp to `folder`, named for it, making it if it's missing.
func folderLink(folder string) (string, error) {
	sum := sha256.Sum256([]byte(folder))
	link := filepath.Join("/tmp", "network-namespace-"+hex.EncodeToString(sum[:8]))

	if target, err := os.Readlink(link); err == nil && target == folder {
		return link, nil
	}

	temp := fmt.Sprintf("%s.%d", link, os.Getpid())
	if err := os.Symlink(folder, temp); err != nil && !errors.Is(err, os.ErrExist) {
		return "", err
	}

	if err := os.Rename(temp, link); err != nil {
		_ = os.Remove(temp)
		return "", err
	}

	return link, nil
}
