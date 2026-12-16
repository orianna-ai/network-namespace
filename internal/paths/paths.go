// Package paths says where namespaces keep their files. Every function takes `root`, the folder
// that holds every namespace, which create, the daemon and the client all agree on. Each namespace
// has a folder of its own in it, named for the namespace.
package paths

import "path/filepath"

// Dir is the folder of the namespace `name`. Its other files are in it.
func Dir(root, name string) string { return filepath.Join(root, name) }

// APISocket is the socket the namespace's daemon serves the API on.
func APISocket(root, name string) string { return filepath.Join(Dir(root, name), "api.sock") }

// ExecSocket is the socket exec runs commands in the namespace through.
func ExecSocket(root, name string) string { return filepath.Join(Dir(root, name), "exec.sock") }

// Log is the daemon's log, which each start of the namespace appends to.
func Log(root, name string) string { return filepath.Join(Dir(root, name), "log") }

// Lock is the file create locks while it checks for the namespace and starts it.
func Lock(root, name string) string { return filepath.Join(Dir(root, name), "lock") }

// DockerIPLock is the file that locks `ip` for the one namespace whose Docker containers publish
// their ports on it. It's in the folder .docker-ip, which no namespace can be named, as names
// can't start with '.'.
func DockerIPLock(root, ip string) string { return filepath.Join(root, ".docker-ip", ip+".lock") }
