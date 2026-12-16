// Package paths says where namespaces keep their files. Every function takes `root`, the folder
// that holds them all, which create, the daemon and the client agree on. Each namespace has a
// folder in root/namespace, and each IP a namespace's Docker containers publish on has a folder in
// root/ip.
package paths

import "path/filepath"

// NamespacesDir is the folder that holds every namespace's folder, which list reads.
func NamespacesDir(root string) string { return filepath.Join(root, "namespace") }

// NamespaceDir is the folder of the namespace `name`. Its other files are in it.
func NamespaceDir(root, name string) string { return filepath.Join(NamespacesDir(root), name) }

// APISocket is the socket the namespace's daemon serves the API on.
func APISocket(root, name string) string {
	return filepath.Join(NamespaceDir(root, name), "api.sock")
}

// ExecSocket is the socket exec runs commands in the namespace through.
func ExecSocket(root, name string) string {
	return filepath.Join(NamespaceDir(root, name), "exec.sock")
}

// LogFile is the daemon's log, which each start of the namespace appends to.
func LogFile(root, name string) string { return filepath.Join(NamespaceDir(root, name), "log") }

// NamespaceLock is the file create and replace lock while they check for the namespace and start
// it, delete while it removes the namespace's folder, and list while it removes stale sockets.
func NamespaceLock(root, name string) string {
	return filepath.Join(NamespaceDir(root, name), "lock")
}

// IPDir is the folder of `ip`, an address a namespace's Docker containers publish ports on.
func IPDir(root, ip string) string { return filepath.Join(root, "ip", ip) }

// IPLock is the file that reserves `ip` for the one namespace whose Docker containers publish
// their ports on it.
func IPLock(root, ip string) string { return filepath.Join(IPDir(root, ip), "lock") }
