package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// These tests run the real binary, so they need what it needs from the kernel: unprivileged user
// and network namespaces and an openable /dev/net/tun. They skip where those aren't available.

var (
	buildOnce sync.Once
	binary    string
	buildErr  error
)

// cli runs the binary with a home directory of its own, so tests don't see each other's
// namespaces.
type cli struct {
	t    *testing.T
	bin  string
	home string
	env  []string
}

// newCLI builds the binary, once for every test, and skips the test if it can't create a
// namespace here.
func newCLI(t *testing.T) cli {
	t.Helper()

	buildOnce.Do(func() {
		dir, err := os.MkdirTemp("", "network-namespace-test")
		if err != nil {
			buildErr = err
			return
		}

		binary = filepath.Join(dir, "network-namespace")
		command := exec.Command("go", "build", "-o", binary, ".")

		command.Env = append(os.Environ(), "CGO_ENABLED=0")

		if out, err := command.CombinedOutput(); err != nil {
			buildErr = fmt.Errorf("%v: %s", err, out)
		}
	})

	if buildErr != nil {
		t.Fatal(buildErr)
	}

	home := shortTempDir(t)
	c := cli{t: t, bin: binary, home: home, env: append(os.Environ(), "HOME="+home)}

	probe := c.command("configure", "probe")
	if out, err := probe.CombinedOutput(); err != nil {
		t.Skipf("can't create namespaces here: %v: %s", err, out)
	}

	_ = c.command("delete", "probe").Run()

	return c
}

// dir is where the binary keeps namespaces.
func (c cli) dir() string {
	return filepath.Join(c.home, ".network-namespace")
}

// shortTempDir makes a directory with a short path, removed when the test ends. It's not
// t.TempDir, whose path has the test's name in it, because a namespace's socket paths must fit in
// 107 bytes.
func shortTempDir(t *testing.T) string {
	t.Helper()

	dir, err := os.MkdirTemp("", "nn")
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = os.RemoveAll(dir) })

	return dir
}

// command is the binary run with `args` in the test's home directory.
func (c cli) command(args ...string) *exec.Cmd {
	command := exec.Command(c.bin, args...)
	command.Env = c.env

	return command
}

// run runs the binary and returns its stdout and exit code, logging its stderr if it fails.
func (c cli) run(args ...string) (string, int) {
	c.t.Helper()

	out, _, code := c.runWithStderr(args...)

	return out, code
}

// runWithStderr runs the binary and returns its stdout, stderr and exit code.
func (c cli) runWithStderr(args ...string) (string, string, int) {
	c.t.Helper()

	command := c.command(args...)

	var stderr strings.Builder

	command.Stderr = &stderr

	out, err := command.Output()
	if err != nil && command.ProcessState == nil {
		c.t.Fatalf("%v: %v", args, err)
	}

	if code := command.ProcessState.ExitCode(); code != 0 {
		c.t.Logf("%v exited %d: %s", args, code, stderr.String())
	}

	return string(out), stderr.String(), command.ProcessState.ExitCode()
}

// start starts the binary in the background, and kills it when the test ends.
func (c cli) start(args ...string) *exec.Cmd {
	c.t.Helper()

	command := c.command(args...)
	if err := command.Start(); err != nil {
		c.t.Fatal(err)
	}

	c.t.Cleanup(func() {
		_ = command.Process.Kill()
		_ = command.Wait()
	})

	return command
}

// namespace configures the namespace `name` with `args`, deletes it when the test ends, and
// returns it as configure prints it.
func (c cli) namespace(name string, args ...string) string {
	c.t.Helper()

	out, code := c.run(append([]string{"configure", name}, args...)...)
	if code != 0 {
		c.t.Fatalf("configure %s exited %d", name, code)
	}

	c.t.Cleanup(func() { _ = c.command("delete", name).Run() })

	return out
}
