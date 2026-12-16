//go:build linux

package e2e

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

// TestExitCodeAndCleanup checks that exec exits with its command's exit code, and processes the
// command left behind end when the namespace is deleted.
func TestExitCodeAndCleanup(t *testing.T) {
	c := newCLI(t)
	c.namespace("exit")

	marker := fmt.Sprintf("%d.%d", 300, time.Now().UnixNano()%1000)

	script := "sleep " + marker + " >/dev/null 2>&1 & exit 7"
	if _, code := c.run("exec", "exit", "--", "sh", "-c", script); code != 7 {
		t.Fatalf("exec exited %d, want 7", code)
	}

	if _, code := c.run("delete", "exit"); code != 0 {
		t.Fatalf("delete exited %d", code)
	}

	time.Sleep(500 * time.Millisecond)

	matches, _ := filepath.Glob("/proc/[0-9]*/cmdline")
	for _, path := range matches {
		cmdline, _ := os.ReadFile(path)
		if strings.Contains(string(cmdline), marker) {
			t.Errorf("%s survived the namespace", strings.ReplaceAll(string(cmdline), "\x00", " "))
		}
	}
}

// TestExecSignal checks that interrupting one exec ends its command with exit status 130, and
// leaves the namespace and its other commands running.
func TestExecSignal(t *testing.T) {
	c := newCLI(t)
	c.namespace("signal")

	interrupted := c.start("exec", "signal", "--", "sleep", "60")

	other := c.command("exec", "signal", "--", "sh", "-c", "sleep 2; echo done")

	var out strings.Builder

	other.Stdout = &out

	if err := other.Start(); err != nil {
		t.Fatal(err)
	}

	time.Sleep(500 * time.Millisecond)

	_ = interrupted.Process.Signal(os.Interrupt)
	_ = interrupted.Wait()

	if code := interrupted.ProcessState.ExitCode(); code != 130 {
		t.Errorf("interrupted exec exited %d, want 130", code)
	}

	if err := other.Wait(); err != nil || out.String() != "done\n" {
		t.Errorf("the other command: %v, %q; want it to finish", err, out.String())
	}
}

// TestExecTimeoutEndsAStoppedCommand checks that timeout(1) ends a command exec runs that has
// stopped, as timeout sends SIGCONT after SIGTERM, and exec passes both on.
func TestExecTimeoutEndsAStoppedCommand(t *testing.T) {
	needs(t, "timeout")

	c := newCLI(t)
	c.namespace("stopped")

	command := exec.Command("timeout", "1", c.bin, "exec", "stopped", "sh", "-c", "kill -STOP $$")
	command.Env = c.env

	if err := command.Start(); err != nil {
		t.Fatal(err)
	}

	done := make(chan struct{})

	go func() {
		_ = command.Wait()

		close(done)
	}()

	select {
	case <-done:
	case <-time.After(10 * time.Second):
		_ = command.Process.Kill()

		t.Fatal("timeout 1 exec of a stopped command ran over 10s")
	}

	if code := command.ProcessState.ExitCode(); code != 124 {
		t.Errorf("timeout exited %d, want 124", code)
	}
}

// TestExecDoesNotInheritTheHelperSocket checks that commands inside don't inherit the socket the
// daemon talks to the helper over.
func TestExecDoesNotInheritTheHelperSocket(t *testing.T) {
	c := newCLI(t)
	c.namespace("fds")

	out, code := c.run("exec", "fds", "--", "sh", "-c", "readlink /proc/$$/fd/3 || true")
	if code != 0 || strings.Contains(out, "socket:") {
		t.Errorf("exec: %d, %q; want fd 3 not to be a socket", code, out)
	}
}

// TestOwnProc checks that /proc inside shows the namespace's own pids, so that a command's pid is
// its pid in /proc, and that a command inside can create a namespace of its own.
func TestOwnProc(t *testing.T) {
	c := newCLI(t)
	c.namespace("proc")

	script := `echo $$; exec cut -d" " -f1 /proc/self/stat`

	out, code := c.run("exec", "proc", "--", "sh", "-c", script)
	if lines := strings.Fields(out); code != 0 || len(lines) != 2 || lines[0] != lines[1] {
		t.Errorf("exec: %d, %q; want the shell's pid twice", code, out)
	}

	out, code = c.run("exec", "proc", "--", c.bin, "create", "nested")
	if code != 0 {
		t.Errorf("create inside: %d, %q; want 0", code, out)
	}

	_ = c.command("delete", "nested").Run()
}

// TestOwnProcWhereProcIsCovered checks that commands see their own pids in /proc where the host
// covers part of it, as Kubernetes does, which leaves a namespace unable to mount a /proc of its
// own.
func TestOwnProcWhereProcIsCovered(t *testing.T) {
	c := newCLI(t)
	needs(t, "unshare")

	cover := `mount --bind /dev/null /proc/uptime && exec "$@"`
	create := exec.Command("unshare", "--user", "--map-root-user", "--mount", "--",
		"sh", "-c", cover, "sh", c.bin, "create", "covered")
	create.Env = c.env

	if out, err := create.CombinedOutput(); err != nil {
		t.Skipf("can't cover /proc/uptime here: %v: %s", err, out)
	}

	t.Cleanup(func() { c.run("delete", "covered") })

	script := `echo $$; exec cut -d" " -f1 /proc/self/stat`

	out, code := c.run("exec", "covered", "--", "sh", "-c", script)
	if lines := strings.Fields(out); code != 0 || len(lines) != 2 || lines[0] != lines[1] {
		t.Errorf("exec: %d, %q; want the shell's pid twice", code, out)
	}
}

// TestExecHasNoCapabilities checks that commands inside have no capabilities, nor any they could
// gain from a file's inheritable capabilities.
func TestExecHasNoCapabilities(t *testing.T) {
	c := newCLI(t)
	c.namespace("caps")

	out, code := c.run("exec", "caps", "--", "grep", "^Cap[IPEA]", "/proc/self/status")
	if code != 0 || strings.Count(out, "0000000000000000") != 4 {
		t.Errorf("exec: %d, %q; want no capabilities", code, out)
	}
}

// TestExecStartFailure checks that exec exits 127 for a command it can't find and 126 for one it
// can't run, and says why. It takes a command without --.
func TestExecStartFailure(t *testing.T) {
	c := newCLI(t)
	c.namespace("fail")

	file := filepath.Join(t.TempDir(), "not-executable")
	if err := os.WriteFile(file, []byte("echo hi\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name    string
		command []string
		code    int
		stderr  string
	}{
		{"not on PATH", []string{"no-such-command"}, 127, "no-such-command: not found on PATH"},
		{"no such file", []string{"/no/such/command"}, 127, "no such file or directory"},
		{"not executable", []string{file}, 126, "permission denied"},
		{"a directory", []string{t.TempDir()}, 126, "permission denied"},
		{"exits 3", []string{"sh", "-c", "exit 3"}, 3, ""},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			args := append([]string{"exec", "fail"}, test.command...)
			if _, stderr, code := c.with(t).runWithStderr(args...); code != test.code ||
				!strings.Contains(stderr, test.stderr) {
				t.Errorf("exec exited %d: %q; want %d: %q", code, stderr, test.code, test.stderr)
			}
		})
	}

	out, _ := c.run("exec", "fail", "ls", "-d", "/")
	if out != "/\n" {
		t.Errorf("exec fail ls -d / = %q", out)
	}

	onPath := c
	onPath.env = append(slices.Clone(c.env), "PATH="+filepath.Dir(file)+":"+os.Getenv("PATH"))

	_, stderr, code := onPath.runWithStderr("exec", "fail", "not-executable")
	if code != 126 || !strings.Contains(stderr, "not executable") {
		t.Errorf("exec of a file on PATH that isn't executable exited %d: %q", code, stderr)
	}
}

// TestExecNotRunning checks that exec exits 125 when it fails itself, as when the namespace isn't
// running.
func TestExecNotRunning(t *testing.T) {
	c := newCLI(t)

	_, stderr, code := c.runWithStderr("exec", "missing", "true")
	if code != 125 || !strings.Contains(stderr, "no namespace of that name is running") {
		t.Errorf("exec in a namespace that isn't running exited %d: %q", code, stderr)
	}
}

// TestKilledExecEndsItsCommand checks that killing exec with SIGKILL, as a caller ending a boot
// with kill -9 -PGID does, ends its command and every process the command started, though exec
// can't pass SIGKILL on, and a process ignores SIGHUP.
func TestKilledExecEndsItsCommand(t *testing.T) {
	c := newCLI(t)

	tests := []struct {
		name   string
		script string
	}{
		{"a grandchild", "sleep MARKER & wait"},
		{"a grandchild that ignores SIGHUP", "nohup sleep MARKER >/dev/null 2>&1 & wait"},
		{"a command that ignores SIGHUP", "trap '' HUP; sleep MARKER & wait"},
		{"a command that traps SIGHUP", "trap : HUP; sleep MARKER & while :; do wait; done"},
	}

	for i, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			c := c.with(t)
			c.namespace("killed")

			marker := fmt.Sprintf("%d.%d", 500+i, time.Now().UnixNano()%1000)

			client := c.command("exec", "killed", "--", "sh", "-c",
				strings.ReplaceAll(test.script, "MARKER", marker))
			client.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}

			if err := client.Start(); err != nil {
				t.Fatal(err)
			}

			if !eventually(func() bool { return len(running(marker)) > 0 }, 5*time.Second) {
				t.Fatal("the command didn't start")
			}

			_ = syscall.Kill(-client.Process.Pid, syscall.SIGKILL)
			_ = client.Wait()

			if !eventually(func() bool { return len(running(marker)) == 0 }, 5*time.Second) {
				t.Errorf("survived exec: %q", running(marker))
			}

			_ = c.command("delete", "killed").Run()
		})
	}
}

// TestExecSignalsReachTheGroup checks that a signal exec passes on reaches every process in its
// command's process group, as a terminal's does, not only the command: a foreground child of a
// shell that traps the signal ends.
func TestExecSignalsReachTheGroup(t *testing.T) {
	c := newCLI(t)

	tests := []struct {
		name   string
		signal syscall.Signal
		trap   string
	}{
		{"SIGTERM", syscall.SIGTERM, "TERM"},
		{"SIGINT", syscall.SIGINT, "INT"},
		{"SIGHUP", syscall.SIGHUP, "HUP"},
	}

	for i, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			c := c.with(t)
			c.namespace("group")

			marker := fmt.Sprintf("%d.%d", 600+i, time.Now().UnixNano()%1000)
			script := fmt.Sprintf("trap : %s; sleep %s; while :; do sleep 0.1; done",
				test.trap, marker)

			client := c.start("exec", "group", "--", "sh", "-c", script)

			if !eventually(func() bool { return sleeping(marker) }, 5*time.Second) {
				t.Fatal("the command didn't start")
			}

			_ = client.Process.Signal(test.signal)

			if !eventually(func() bool { return !sleeping(marker) }, 5*time.Second) {
				t.Errorf("%s didn't reach the command's child", test.name)
			}

			_ = c.command("delete", "group").Run()
		})
	}
}

// sleeping reports whether a sleep whose command line contains `marker` is running.
func sleeping(marker string) bool {
	return slices.ContainsFunc(running(marker), func(cmdline string) bool {
		return strings.HasPrefix(cmdline, "sleep ")
	})
}
