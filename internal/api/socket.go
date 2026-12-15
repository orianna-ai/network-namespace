package api

import (
	"os"
	"path/filepath"
)

// Dir is where namespaces serve their APIs and write their logs.
func Dir() string {
	dir := os.Getenv("XDG_RUNTIME_DIR")
	if dir == "" {
		dir = os.TempDir()
	}

	return filepath.Join(dir, "network-namespace")
}

// SocketPath, ExecSocketPath and LogPath are the namespace `name`'s API sockets and log.
func SocketPath(name string) string     { return filepath.Join(Dir(), name+".sock") }
func ExecSocketPath(name string) string { return filepath.Join(Dir(), name+".exec.sock") }
func LogPath(name string) string        { return filepath.Join(Dir(), name+".log") }
