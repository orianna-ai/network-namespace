// Package shim builds the library that dyld loads into every command of a namespace on macOS, and
// writes the routes it reads.
package shim

import (
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/orianna-ai/network-namespace/internal/api"
)

//go:embed shim.c
var source []byte

// Variables are the variables that put a command in a namespace, besides DYLD_INSERT_LIBRARIES.
const (
	// NameVariable names the namespace.
	NameVariable = "NETWORK_NAMESPACE"

	// AddressVariable is the namespace's loopback address.
	AddressVariable = "NETWORK_NAMESPACE_ADDRESS"

	// DirVariable is the namespace's folder, which holds its routes.
	DirVariable = "NETWORK_NAMESPACE_DIR"

	// PathVariable is the shim's path, which shells export as DYLD_INSERT_LIBRARIES again.
	PathVariable = "NETWORK_NAMESPACE_SHIM"
)

// Path returns the shim's library in `root`, and builds it there first if it isn't.
func Path(root string) (string, error) {
	sum := sha256.Sum256(source)
	dir := filepath.Join(root, "shim")
	path := filepath.Join(dir, hex.EncodeToString(sum[:8])+".dylib")

	if _, err := os.Stat(path); err == nil {
		return path, nil
	}

	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}

	return path, build(dir, path)
}

// build compiles the shim into `path`, through a temporary file in `dir`.
func build(dir, path string) error {
	src, err := os.CreateTemp(dir, "shim-*.c")
	if err != nil {
		return err
	}
	defer os.Remove(src.Name())

	if _, err := src.Write(source); err != nil {
		src.Close()
		return err
	}

	src.Close()

	temp := strings.TrimSuffix(src.Name(), ".c") + ".dylib"
	defer os.Remove(temp)

	cc := exec.Command(
		"cc", "-dynamiclib", "-O2", "-Wall", "-arch", "arm64", "-arch", "x86_64",
		"-o", temp, src.Name(),
	)

	if output, err := cc.CombinedOutput(); err != nil {
		return fmt.Errorf("build the shim: %w: %s", err, output)
	}

	return os.Rename(temp, path)
}

// WriteRoutes writes the routes the shim reads, `routes`' to the host and to the internet, to
// `path`.
func WriteRoutes(path string, routes []api.Route) error {
	var b strings.Builder

	for _, route := range routes {
		switch {
		case route.ToHost != nil:
			fmt.Fprintf(&b, "host %d %d\n", route.ToHost.InternalPort, route.ToHost.ExternalPort)
		case route.ToInternet != nil:
			fmt.Fprintf(&b, "internet %d\n", route.ToInternet.ExternalPort)
		}
	}

	temp := path + ".new"
	if err := os.WriteFile(temp, []byte(b.String()), 0o600); err != nil {
		return err
	}

	return os.Rename(temp, path)
}

// Env is `env` with the variables that put a command in the namespace `name`, at `address` with
// its files in `dir`, through the shim at `path`.
func Env(env []string, name, address, dir, path string) []string {
	set := map[string]string{
		"DYLD_INSERT_LIBRARIES": path,
		NameVariable:            name,
		AddressVariable:         address,
		DirVariable:             dir,
		PathVariable:            path,
	}

	result := make([]string, 0, len(env)+len(set))

	for _, kv := range env {
		key, _, _ := strings.Cut(kv, "=")
		if _, ok := set[key]; !ok {
			result = append(result, kv)
		}
	}

	for key, value := range set {
		result = append(result, key+"="+value)
	}

	return result
}
