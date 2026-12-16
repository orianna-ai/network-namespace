package api

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"path/filepath"
)

// Dir is the directory of the namespace `name` in `dir`, which holds its name, sockets, log and
// lock. It's named for the first 32 hex digits of the SHA-256 of the name, so any name fits.
func Dir(dir, name string) string {
	sum := sha256.Sum256([]byte(name))
	return filepath.Join(dir, hex.EncodeToString(sum[:])[:32])
}

// NamePath is the file that holds the namespace's name, which list reads.
func NamePath(dir, name string) string { return filepath.Join(Dir(dir, name), "name") }

// SocketPath is the namespace's API socket.
func SocketPath(dir, name string) string { return filepath.Join(Dir(dir, name), "api.sock") }

// ExecSocketPath is the namespace's exec socket.
func ExecSocketPath(dir, name string) string { return filepath.Join(Dir(dir, name), "exec.sock") }

// LogPath is the namespace's log.
func LogPath(dir, name string) string { return filepath.Join(Dir(dir, name), "log") }

// LockPath is the file configure locks while it checks for the namespace and starts it.
func LockPath(dir, name string) string { return filepath.Join(Dir(dir, name), "lock") }

// maxSocketPath is the longest path a Unix socket can have on Linux, without its trailing NUL.
const maxSocketPath = 107

// CheckSocketPaths reports whether the namespace's socket paths are too long for Unix sockets.
// They're as long for every name, so only `dir` makes them too long.
func CheckSocketPaths(dir, name string) error {
	for _, path := range []string{SocketPath(dir, name), ExecSocketPath(dir, name)} {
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
