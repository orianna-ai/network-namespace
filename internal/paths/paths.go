// Package paths says where namespaces keep their files. Each namespace has a folder of its own in
// the namespaces' folder, named for the first 32 hex digits of the SHA-256 of its name, so any name
// fits.
package paths

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"path/filepath"
)

// maxSocketPath is the longest path a Unix socket can have on Linux, without its trailing NUL.
const maxSocketPath = 107

// Dir is the folder of the namespace `name` in `root`, the namespaces' folder.
func Dir(root, name string) string {
	sum := sha256.Sum256([]byte(name))
	return filepath.Join(root, hex.EncodeToString(sum[:])[:32])
}

// NameFile holds the namespace's name, which list reads.
func NameFile(root, name string) string { return filepath.Join(Dir(root, name), "name") }

// APISocket is the socket the namespace's daemon serves the API on.
func APISocket(root, name string) string { return filepath.Join(Dir(root, name), "api.sock") }

// ExecSocket is the socket exec runs commands in the namespace through.
func ExecSocket(root, name string) string { return filepath.Join(Dir(root, name), "exec.sock") }

// Log is the daemon's log, which each start of the namespace appends to.
func Log(root, name string) string { return filepath.Join(Dir(root, name), "log") }

// Lock is the file create locks while it checks for the namespace and starts it.
func Lock(root, name string) string { return filepath.Join(Dir(root, name), "lock") }

// DockerIPLock is the file in `root` that locks `ip` for the one namespace whose Docker containers
// publish their ports on it.
func DockerIPLock(root, ip string) string { return filepath.Join(root, ip+".lock") }

// CheckSocketLengths reports whether the namespace's socket paths are too long for Unix sockets.
// They're as long for every name, so only `root` makes them too long.
func CheckSocketLengths(root, name string) error {
	for _, path := range []string{APISocket(root, name), ExecSocket(root, name)} {
		if len(path) > maxSocketPath {
			return fmt.Errorf(
				"%s is %d bytes, and a Unix socket's path can be at most %d: use a shorter HOME",
				path,
				len(path),
				maxSocketPath,
			)
		}
	}

	return nil
}
