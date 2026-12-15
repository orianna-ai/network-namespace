package api

import (
	"os"
	"path/filepath"
)

// Dir is where namespaces serve their APIs and write their logs: ~/.network-namespace, or a
// directory in the temporary directory if there's no home directory.
func Dir() string {
	home, err := os.UserHomeDir()
	if err != nil {
		home = os.TempDir()
	}
	return filepath.Join(home, ".network-namespace")
}

// SocketPath, ExecSocketPath and LogPath are the namespace `name`'s API sockets and log.
func SocketPath(name string) string     { return filepath.Join(Dir(), name+".sock") }
func ExecSocketPath(name string) string { return filepath.Join(Dir(), name+".exec.sock") }
func LogPath(name string) string        { return filepath.Join(Dir(), name+".log") }
