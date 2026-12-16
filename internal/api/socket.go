package api

import (
	"fmt"
	"path/filepath"
)

// Dir is the directory of the namespace `name` in `dir`, which holds its sockets, log and lock.
func Dir(dir, name string) string { return filepath.Join(dir, name) }

// SocketPath is the namespace's API socket.
func SocketPath(dir, name string) string { return filepath.Join(dir, name, "api.sock") }

// ExecSocketPath is the namespace's exec socket.
func ExecSocketPath(dir, name string) string { return filepath.Join(dir, name, "exec.sock") }

// LogPath is the namespace's log.
func LogPath(dir, name string) string { return filepath.Join(dir, name, "log") }

// LockPath is the file configure locks while it checks for the namespace and starts it.
func LockPath(dir, name string) string { return filepath.Join(dir, name, "lock") }

// maxSocketPath is the longest path a Unix socket can have on Linux, without its trailing NUL.
const maxSocketPath = 107

// CheckSocketPaths reports whether the namespace's socket paths are too long for Unix sockets.
func CheckSocketPaths(dir, name string) error {
	for _, path := range []string{SocketPath(dir, name), ExecSocketPath(dir, name)} {
		if len(path) > maxSocketPath {
			return fmt.Errorf(
				"%s is %d bytes, and a Unix socket's path can be at most %d: "+
					"use a shorter name, or a shorter HOME",
				path,
				len(path),
				maxSocketPath,
			)
		}
	}

	return nil
}
