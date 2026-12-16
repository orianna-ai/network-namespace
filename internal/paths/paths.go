// Package paths says where namespaces keep their files. Each namespace has a folder of its own in
// the namespaces' folder, named for the namespace.
package paths

import "path/filepath"

// Dir is the folder of the namespace `name` in `root`, the namespaces' folder. The other paths
// are in it.
func Dir(root, name string) string { return filepath.Join(root, name) }

// APISocket is the socket the namespace's daemon serves the API on.
func APISocket(dir string) string { return filepath.Join(dir, "api.sock") }

// ExecSocket is the socket exec runs commands in the namespace through.
func ExecSocket(dir string) string { return filepath.Join(dir, "exec.sock") }

// Log is the daemon's log, which each start of the namespace appends to.
func Log(dir string) string { return filepath.Join(dir, "log") }

// Lock is the file create locks while it checks for the namespace and starts it.
func Lock(dir string) string { return filepath.Join(dir, "lock") }

// DockerIPLock is the file in `root` that locks `ip` for the one namespace whose Docker containers
// publish their ports on it. It's in the folder .docker-ip, which no namespace can be named, as
// names can't start with '.'.
func DockerIPLock(root, ip string) string { return filepath.Join(root, ".docker-ip", ip+".lock") }
