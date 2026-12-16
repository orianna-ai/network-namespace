// Package shim builds the library that dyld loads into each command of a namespace on macOS, and
// writes what it reads: the routes, and the environment that names the namespace. The library
// itself is c/shim.c.
package shim

import (
	"net/netip"
	"strings"
)

// The environment variables the library reads, which put a command in a namespace.
const (
	// InsertLibrariesEnv is the variable dyld loads the library from.
	InsertLibrariesEnv = "DYLD_INSERT_LIBRARIES"

	// NameEnv names the namespace.
	NameEnv = "NETWORK_NAMESPACE"

	// LoopbackIPEnv is the namespace's loopback address, 127.0.0.N.
	LoopbackIPEnv = "NETWORK_NAMESPACE_LOOPBACK_IP"

	// DirEnv is the namespace's folder, which holds its routes.
	DirEnv = "NETWORK_NAMESPACE_DIR"

	// LibraryPathEnv is the library's path, which the library has shells export as
	// DYLD_INSERT_LIBRARIES again, as macOS strips that from the shells under /bin.
	LibraryPathEnv = "NETWORK_NAMESPACE_SHIM_PATH"
)

// Namespace is what the library needs to know of a namespace.
type Namespace struct {
	// Name names the namespace.
	Name string

	// LoopbackIP is the namespace's loopback address, where its commands listen.
	LoopbackIP netip.Addr

	// Dir is the namespace's folder, which holds its routes.
	Dir string
}

// Env returns `env` with the variables that put a command in `namespace`, through the library at
// `libraryPath`, in place of any it had.
func Env(env []string, namespace Namespace, libraryPath string) []string {
	set := [][2]string{
		{InsertLibrariesEnv, libraryPath},
		{NameEnv, namespace.Name},
		{LoopbackIPEnv, namespace.LoopbackIP.String()},
		{DirEnv, namespace.Dir},
		{LibraryPathEnv, libraryPath},
	}

	result := make([]string, 0, len(env)+len(set))

	for _, kv := range env {
		if !isSet(kv, set) {
			result = append(result, kv)
		}
	}

	for _, pair := range set {
		result = append(result, pair[0]+"="+pair[1])
	}

	return result
}

// isSet reports whether `kv`, a KEY=VALUE, sets one of the keys in `set`.
func isSet(kv string, set [][2]string) bool {
	key, _, _ := strings.Cut(kv, "=")

	for _, pair := range set {
		if pair[0] == key {
			return true
		}
	}

	return false
}
