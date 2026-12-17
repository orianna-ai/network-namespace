// Package paths says where namespaces keep their files, as typed folders: a [RootDir] holds a
// [NamespaceDir] for each namespace and an [IPDir] for each IP a namespace's Docker containers
// publish on.
package paths

import (
	"net/netip"
	"path/filepath"
)

// RootDir is the folder that holds every namespace's folder and every IP's folder, which create,
// the daemon and the client agree on.
type RootDir string

// Namespaces is the folder that holds every namespace's folder, which list reads.
func (r RootDir) Namespaces() string { return filepath.Join(string(r), "namespace") }

// Namespace is the folder of the namespace `name`.
func (r RootDir) Namespace(name string) NamespaceDir {
	return NamespaceDir(filepath.Join(r.Namespaces(), name))
}

// IP is the folder of `ip`, an address a namespace's Docker containers publish ports on.
func (r RootDir) IP(ip netip.Addr) IPDir {
	return IPDir(filepath.Join(string(r), "ip", ip.String()))
}

// NamespaceDir is a namespace's folder, which holds its sockets, log and lock.
type NamespaceDir string

// APISocket is the socket the namespace's daemon serves the API on.
func (d NamespaceDir) APISocket() string { return filepath.Join(string(d), "api.sock") }

// ExecSocket is the socket exec runs commands in the namespace through.
func (d NamespaceDir) ExecSocket() string { return filepath.Join(string(d), "exec.sock") }

// LogFile is the daemon's log, which each start of the namespace appends to.
func (d NamespaceDir) LogFile() string { return filepath.Join(string(d), "log") }

// LockFile is the file create locks while it checks for the namespace and starts it, delete while
// it removes the namespace's folder, and list while it removes stale sockets.
func (d NamespaceDir) LockFile() string { return filepath.Join(string(d), "lock") }

// ForwardsFile lists the host ports the namespace's from_host routes listen on, as JSON, which
// other namespaces' routes to the host don't reach.
func (d NamespaceDir) ForwardsFile() string { return filepath.Join(string(d), "forwards.json") }

// IPDir is the folder of an IP a namespace's Docker containers publish ports on.
type IPDir string

// LockFile is the file that reserves the IP for the one namespace whose Docker containers publish
// their ports on it.
func (d IPDir) LockFile() string { return filepath.Join(string(d), "lock") }
