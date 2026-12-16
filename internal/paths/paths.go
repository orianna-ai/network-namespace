// Package paths lays out the files namespaces keep in the folder they share.
package paths

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"path/filepath"
)

// maxSocketPath is the longest path a Unix socket can have on Linux, without its trailing NUL.
const maxSocketPath = 107

// Namespace is where one namespace keeps its files: a folder of its own in the namespaces' folder,
// named for the first 32 hex digits of the SHA-256 of its name, so any name fits.
type Namespace struct {
	// Dir is the namespace's folder.
	Dir string

	// NameFile holds the namespace's name, which list reads.
	NameFile string

	// Socket is the API socket.
	Socket string

	// ExecSocket is the exec socket.
	ExecSocket string

	// Log is the daemon's log, which each start of the namespace appends to.
	Log string

	// Lock is the file create locks while it checks for the namespace and starts it.
	Lock string
}

// New lays out the files of the namespace `name` in `root`, the namespaces' folder.
func New(root, name string) Namespace {
	sum := sha256.Sum256([]byte(name))
	dir := filepath.Join(root, hex.EncodeToString(sum[:])[:32])

	return Namespace{
		Dir:        dir,
		NameFile:   filepath.Join(dir, "name"),
		Socket:     filepath.Join(dir, "api.sock"),
		ExecSocket: filepath.Join(dir, "exec.sock"),
		Log:        filepath.Join(dir, "log"),
		Lock:       filepath.Join(dir, "lock"),
	}
}

// CheckSockets reports whether the namespace's socket paths are too long for Unix sockets. They're
// as long for every name, so only the namespaces' folder makes them too long.
func (n Namespace) CheckSockets() error {
	for _, path := range []string{n.Socket, n.ExecSocket} {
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

// IPLock is the file in `root` that locks `ip` for the one namespace whose Docker containers
// publish their ports on it.
func IPLock(root, ip string) string {
	return filepath.Join(root, ip+".lock")
}
