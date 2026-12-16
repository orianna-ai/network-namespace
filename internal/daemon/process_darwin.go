package daemon

import (
	"fmt"
	"log/slog"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"

	"github.com/orianna-ai/network-namespace/internal/loopback"
)

// killAll kills each process the library registered in `dir`: a file named for its PID that
// holds when it started, so a PID since given to another process is left alone.
func killAll(dir string) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}

	for _, entry := range entries {
		path := filepath.Join(dir, entry.Name())

		pid, err := strconv.Atoi(entry.Name())
		if err == nil && sameProcess(pid, path) {
			if err := unix.Kill(pid, unix.SIGKILL); err != nil {
				slog.Warn("kill a command inside", "pid", pid, "err", err)
			}
		}

		_ = os.Remove(path)
	}
}

// sameProcess reports whether the process `pid` started when the file at `path` says.
func sameProcess(pid int, path string) bool {
	data, err := os.ReadFile(path)
	if err != nil {
		return false
	}

	started, err := startTime(pid)

	return err == nil && strings.TrimSpace(string(data)) == started
}

// startTime is when the process `pid` started, as the library writes it: seconds and
// microseconds.
func startTime(pid int) (string, error) {
	info, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
	if err != nil {
		return "", err
	}

	if int(info.Proc.P_pid) != pid {
		return "", fmt.Errorf("no process %d", pid)
	}

	started := info.Proc.P_starttime

	return fmt.Sprintf("%d.%06d", started.Sec, started.Usec), nil
}

// listening lists the ports in `dir`, where the library notes each port a command listens on,
// that commands still listen on at `ip`, and forgets the others.
func listening(dir string, ip netip.Addr) []uint16 {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return []uint16{}
	}

	ports := []uint16{}

	for _, entry := range entries {
		port, err := strconv.ParseUint(entry.Name(), 10, 16)
		if err != nil {
			continue
		}

		if loopback.IsBound(netip.AddrPortFrom(ip, uint16(port)), unix.SOCK_STREAM) {
			ports = append(ports, uint16(port))
		} else {
			_ = os.Remove(filepath.Join(dir, entry.Name()))
		}
	}

	slices.Sort(ports)

	return ports
}
