package api

import "path/filepath"

// SocketPath, ExecSocketPath and LogPath are the namespace `name`'s API sockets and log in `dir`.
func SocketPath(dir, name string) string     { return filepath.Join(dir, name+".sock") }
func ExecSocketPath(dir, name string) string { return filepath.Join(dir, name+".exec.sock") }
func LogPath(dir, name string) string        { return filepath.Join(dir, name+".log") }
