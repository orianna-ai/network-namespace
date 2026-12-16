package daemon

import (
	"net"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"testing"
	"time"
)

// TestKillAll checks that killAll kills a process registered with the time it started, leaves
// one registered with another time alone, and forgets both.
func TestKillAll(t *testing.T) {
	tests := []struct {
		name     string
		started  func(t *testing.T, pid int) string
		wantKill bool
	}{
		{name: "started when registered", started: startedAt, wantKill: true},
		{
			name:    "a PID given to another process",
			started: func(*testing.T, int) string { return "1.000000" },
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			sleep := exec.Command("sleep", "60")
			if err := sleep.Start(); err != nil {
				t.Fatal(err)
			}

			t.Cleanup(func() { _ = sleep.Process.Kill(); _ = sleep.Wait() })

			dir := t.TempDir()
			pid := sleep.Process.Pid
			path := filepath.Join(dir, strconv.Itoa(pid))

			if err := os.WriteFile(path, []byte(test.started(t, pid)+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}

			killAll(dir)

			if got := exited(sleep, 5*time.Second); got != test.wantKill {
				t.Errorf("the process ended: %v, want %v", got, test.wantKill)
			}

			if _, err := os.Stat(path); !os.IsNotExist(err) {
				t.Errorf("killAll left %s", path)
			}
		})
	}
}

// TestListening checks that listening lists the noted ports something is still bound to on the
// namespace's address, and forgets the others.
func TestListening(t *testing.T) {
	ip := netip.MustParseAddr("127.0.0.1")

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()

	bound := uint16(listener.Addr().(*net.TCPAddr).Port)
	dir := t.TempDir()

	for _, name := range []string{strconv.Itoa(int(bound)), "1", "not-a-port"} {
		if err := os.WriteFile(filepath.Join(dir, name), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}

	if got := listening(dir, ip); !slices.Equal(got, []uint16{bound}) {
		t.Errorf("listening = %v, want [%d]", got, bound)
	}

	if _, err := os.Stat(filepath.Join(dir, "1")); !os.IsNotExist(err) {
		t.Error("listening kept a port nothing is bound to")
	}
}

// startedAt is when the process `pid` started, as the library writes it.
func startedAt(t *testing.T, pid int) string {
	t.Helper()

	started, err := startTime(pid)
	if err != nil {
		t.Fatal(err)
	}

	return started
}

// exited reports whether `command` ends within `timeout`.
func exited(command *exec.Cmd, timeout time.Duration) bool {
	done := make(chan struct{})

	go func() {
		_, _ = command.Process.Wait()

		close(done)
	}()

	select {
	case <-done:
		return true
	case <-time.After(timeout):
		return false
	}
}
