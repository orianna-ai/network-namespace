package api

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
)

// Dir is where namespaces serve their APIs and write their logs: under XDG_RUNTIME_DIR, or a
// directory of the caller's own in the temporary directory.
func Dir() string {
	if dir := os.Getenv("XDG_RUNTIME_DIR"); dir != "" {
		return filepath.Join(dir, "network-namespace")
	}

	return filepath.Join(os.TempDir(), fmt.Sprintf("network-namespace-%d", os.Getuid()))
}

// MakeDir creates Dir if it isn't there, and checks it as CheckDir does.
func MakeDir() error {
	if err := os.MkdirAll(Dir(), 0o700); err != nil {
		return err
	}

	return CheckDir()
}

// CheckDir checks that only the caller can put sockets in Dir, if it exists. In a shared temporary
// directory, another user could otherwise make it first and stand in for the caller's namespaces.
func CheckDir() error {
	dir := Dir()

	info, err := os.Lstat(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}

	stat, ok := info.Sys().(*syscall.Stat_t)
	if !info.IsDir() || !ok || int(stat.Uid) != os.Getuid() || info.Mode().Perm()&0o022 != 0 {
		return fmt.Errorf("%s must be a directory only you can write to: remove it, or set XDG_RUNTIME_DIR", dir)
	}

	return nil
}

// SocketPath, ExecSocketPath and LogPath are the namespace `name`'s API sockets and log.
func SocketPath(name string) string     { return filepath.Join(Dir(), name+".sock") }
func ExecSocketPath(name string) string { return filepath.Join(Dir(), name+".exec.sock") }
func LogPath(name string) string        { return filepath.Join(Dir(), name+".log") }
