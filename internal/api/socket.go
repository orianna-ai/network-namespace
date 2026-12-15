package api

import (
	"fmt"
	"os"
	"path/filepath"
	"syscall"
)

// Dir is where namespaces serve their APIs and write their logs: a directory of the caller's own
// in the temporary directory.
func Dir() string {
	return filepath.Join(os.TempDir(), fmt.Sprintf("network-namespace-%d", os.Getuid()))
}

// MakeDir creates Dir if it isn't there, and checks that only the caller can write to it, so
// another user can't make it first and stand in for the caller's namespaces.
func MakeDir() error {
	dir := Dir()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}

	info, err := os.Lstat(dir)
	if err != nil {
		return err
	}

	stat, ok := info.Sys().(*syscall.Stat_t)
	if !info.IsDir() || !ok || int(stat.Uid) != os.Getuid() || info.Mode().Perm()&0o022 != 0 {
		return fmt.Errorf("%s must be a directory only you can write to: remove it", dir)
	}

	return nil
}

// SocketPath, ExecSocketPath and LogPath are the namespace `name`'s API sockets and log.
func SocketPath(name string) string     { return filepath.Join(Dir(), name+".sock") }
func ExecSocketPath(name string) string { return filepath.Join(Dir(), name+".exec.sock") }
func LogPath(name string) string        { return filepath.Join(Dir(), name+".log") }
