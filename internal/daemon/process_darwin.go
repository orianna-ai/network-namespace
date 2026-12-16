package daemon

import (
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

// killAll kills each process the shim registered in `dir`, a file named for its pid that holds
// when it started, so a pid since reused for another process is left alone.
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
				slog.Warn("kill", "pid", pid, "err", err)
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

	info, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
	if err != nil || info.Proc.P_pid != int32(pid) {
		return false
	}

	started := info.Proc.P_starttime

	return strings.TrimSpace(string(data)) ==
		strconv.FormatInt(started.Sec, 10)+"."+leftPad(int64(started.Usec), 6)
}

// leftPad formats `n` with zeros in front to `width` digits.
func leftPad(n int64, width int) string {
	s := strconv.FormatInt(n, 10)
	if len(s) >= width {
		return s
	}

	return strings.Repeat("0", width-len(s)) + s
}

// listening lists the ports in `dir` that commands still listen on at `address`, and forgets the
// others.
func listening(dir string, address netip.Addr) []uint16 {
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

		if loopback.Listening(address, uint16(port), unix.SOCK_STREAM) {
			ports = append(ports, uint16(port))
		} else {
			_ = os.Remove(filepath.Join(dir, entry.Name()))
		}
	}

	slices.Sort(ports)

	return ports
}
