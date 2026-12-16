package shim

import (
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"errors"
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

// errNoCompiler says how to get the compiler the library is built with.
var errNoCompiler = errors.New("macOS needs the Xcode Command Line Tools to build the library " +
	"it loads into commands: install them with xcode-select --install")

// LibraryPath returns the path of the library in `root`, and builds it there first, with the
// Xcode Command Line Tools' cc, if it isn't. Each version of the source and of cc has a library of
// its own.
func LibraryPath(root string) (string, error) {
	version, err := exec.Command("cc", "--version").Output()
	if err != nil {
		return "", fmt.Errorf("%w (cc --version: %w)", errNoCompiler, err)
	}

	dir := paths.ShimDir(root)
	path := filepath.Join(dir, libraryName(source, version))

	if _, err := os.Stat(path); err == nil {
		return path, nil
	}

	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}

	return path, build(dir, path)
}

// libraryName names the library built from `src` by the cc whose --version is `version`.
func libraryName(src, version []byte) string {
	sum := sha256.Sum256(append(append([]byte{}, src...), version...))

	return hex.EncodeToString(sum[:8]) + ".dylib"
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
		return fmt.Errorf("build the library with cc: %w: %s", err, output)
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
