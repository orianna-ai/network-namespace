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

// Files is where one namespace keeps its files: a folder of its own in the namespaces' folder,
// named for the first 32 hex digits of the SHA-256 of its name, so any name fits.
type Files struct {
	// Dir is the namespace's folder.
	Dir string

	// NameFile holds the namespace's name, which list reads.
	NameFile string

	// APISocket is the socket the daemon serves the API on.
	APISocket string

	// ExecSocket is the socket exec runs commands through.
	ExecSocket string

	// Log is the daemon's log, which each start of the namespace appends to.
	Log string

	// Lock is the file create locks while it checks for the namespace and starts it.
	Lock string
}

// Namespace lays out the files of the namespace `name` in `root`, the namespaces' folder.
func Namespace(root, name string) Files {
	sum := sha256.Sum256([]byte(name))
	dir := filepath.Join(root, hex.EncodeToString(sum[:])[:32])

	return Files{
		Dir:        dir,
		NameFile:   filepath.Join(dir, "name"),
		APISocket:  filepath.Join(dir, "api.sock"),
		ExecSocket: filepath.Join(dir, "exec.sock"),
		Log:        filepath.Join(dir, "log"),
		Lock:       filepath.Join(dir, "lock"),
	}
}

// CheckSocketLengths reports whether the namespace's socket paths are too long for Unix sockets.
// They're as long for every name, so only the namespaces' folder makes them too long.
func (f Files) CheckSocketLengths() error {
	for _, path := range []string{f.APISocket, f.ExecSocket} {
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

// DockerIPLock is the file in `root` that locks `ip` for the one namespace whose Docker containers
// publish their ports on it.
func DockerIPLock(root, ip string) string {
	return filepath.Join(root, ip+".lock")
}
