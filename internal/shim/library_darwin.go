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

	"github.com/orianna-ai/network-namespace/internal/paths"
)

//go:embed c/shim.c
var source []byte

// architectures are the slices the library is built for: arm64e for Apple's own programs, which
// load it where System Integrity Protection is off, and x86_64 for programs under Rosetta.
var architectures = []string{"arm64", "arm64e", "x86_64"}

// LibraryPath returns the path of the library in `root`, and builds it there first, with the
// Xcode Command Line Tools' cc, if it isn't. Each version of the source has a library of its own.
func LibraryPath(root string) (string, error) {
	sum := sha256.Sum256(source)
	dir := paths.ShimDir(root)
	path := filepath.Join(dir, hex.EncodeToString(sum[:8])+".dylib")

	if _, err := os.Stat(path); err == nil {
		return path, nil
	}

	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}

	return path, build(dir, path)
}

// build compiles the library into `path`, through temporary files in `dir`, so a library half
// built is never at `path`.
func build(dir, path string) error {
	src, err := os.CreateTemp(dir, "shim-*.c")
	if err != nil {
		return err
	}
	defer os.Remove(src.Name())

	_, err = src.Write(source)
	if closeErr := src.Close(); err == nil {
		err = closeErr
	}

	if err != nil {
		return err
	}

	temp := strings.TrimSuffix(src.Name(), ".c") + ".dylib"
	defer os.Remove(temp)

	cc := exec.Command("cc", compileArgs(src.Name(), temp)...)
	if output, err := cc.CombinedOutput(); err != nil {
		return fmt.Errorf("build the macOS library with cc (install the Xcode Command Line Tools "+
			"with xcode-select --install): %w: %s", err, output)
	}

	return os.Rename(temp, path)
}

// compileArgs are cc's arguments to build the library from `src` into `out`.
func compileArgs(src, out string) []string {
	args := []string{"-dynamiclib", "-O2", "-Wall", "-Wextra", "-o", out}

	for _, arch := range architectures {
		args = append(args, "-arch", arch)
	}

	return append(args, src)
}
