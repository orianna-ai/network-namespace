// Package paths says where namespaces keep their files, as typed folders: a [Root] holds a
// [NamespaceDir] for each namespace and an [IPDir] for each IP a namespace's Docker containers
// publish on.
package paths

import (
	"net/netip"
	"path/filepath"
)

// Root is the folder that holds every namespace's folder and every IP's folder, which create, the
// daemon and the client agree on.
type Root string

// Namespaces is the folder that holds every namespace's folder, which list reads.
func (r Root) Namespaces() string { return filepath.Join(string(r), "namespace") }

// Namespace is the folder of the namespace `name`.
func (r Root) Namespace(name string) NamespaceDir {
	return NamespaceDir(filepath.Join(r.Namespaces(), name))
}

// IP is the folder of `ip`, an address a namespace's Docker containers publish ports on.
func (r Root) IP(ip netip.Addr) IPDir { return IPDir(filepath.Join(string(r), "ip", ip.String())) }

// NamespaceDir is a namespace's folder, which holds its sockets, log and lock.
type NamespaceDir string

// Root is the folder that holds the namespace's folder, and every other namespace's.
func (d NamespaceDir) Root() Root { return Root(filepath.Dir(filepath.Dir(string(d)))) }

// APISocket is the socket the namespace's daemon serves the API on.
func (d NamespaceDir) APISocket() string { return filepath.Join(string(d), "api.sock") }

// ExecSocket is the socket exec runs commands in the namespace through.
func (d NamespaceDir) ExecSocket() string { return filepath.Join(string(d), "exec.sock") }

// LogFile is the daemon's log, which each start of the namespace appends to.
func (d NamespaceDir) LogFile() string { return filepath.Join(string(d), "log") }

// LockFile is the file create locks while it checks for the namespace and starts it, delete while
// it removes the namespace's folder, and list while it removes stale sockets.
func (d NamespaceDir) LockFile() string { return filepath.Join(string(d), "lock") }

// IPDir is the folder of an IP a namespace's Docker containers publish ports on.
type IPDir string

// LockFile is the file that reserves the IP for the one namespace whose Docker containers publish
// their ports on it.
func (d IPDir) LockFile() string { return filepath.Join(string(d), "lock") }

// Shim is the folder that holds the library macOS loads into each command, built once for each
// version of its source and of cc.
func (r Root) Shim() string { return filepath.Join(string(r), "shim") }

// ShimRoutesFile is the file that holds the namespace's routes, for the library in its commands to
// read, on macOS.
func (d NamespaceDir) ShimRoutesFile() string { return filepath.Join(string(d), "shim_routes.txt") }

// PIDs is the folder that holds a file for each process in the namespace, named for its PID, on
// macOS.
func (d NamespaceDir) PIDs() string { return filepath.Join(string(d), "pids") }

// ListeningPorts is the folder that holds a file for each port commands in the namespace listened
// on, named for the port, on macOS.
func (d NamespaceDir) ListeningPorts() string { return filepath.Join(string(d), "listening_ports") }
