//go:build linux

package netns

import (
	"cmp"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"

	"github.com/orianna-ai/network-namespace/internal/api"
	"github.com/orianna-ai/network-namespace/internal/seqpacket"
)

// dropCapabilities empties the calling thread's ambient and inheritable capabilities, so that
// commands it starts get none of the helper's, whether or not their files have capabilities.
func dropCapabilities() error {
	if err := unix.Prctl(unix.PR_CAP_AMBIENT, unix.PR_CAP_AMBIENT_CLEAR_ALL, 0, 0, 0); err != nil {
		return err
	}

	header := unix.CapUserHeader{Version: unix.LINUX_CAPABILITY_VERSION_3}

	var data [2]unix.CapUserData
	if err := unix.Capget(&header, &data[0]); err != nil {
		return err
	}

	data[0].Inheritable, data[1].Inheritable = 0, 0

	return unix.Capset(&header, &data[0])
}

// exec starts a command on the files it was passed: stdin, stdout, stderr and its exit socket, and
// returns its pid. It releases the process, which sets its Pid to -1, as signals go to the
// command's process group by the pid returned.
func (h *helper) exec(r request, files []*os.File) (int, error) {
	defer seqpacket.CloseFiles(files[:3])

	if len(r.Command) == 0 {
		files[3].Close()
		return 0, errors.New("no command")
	}

	path := r.Command[0]
	if filepath.Base(path) == path {
		found, err := lookPath(path, r.Env)
		if err != nil {
			files[3].Close()
			return 0, err
		}

		path = found
	}

	process, err := os.StartProcess(path, r.Command, &os.ProcAttr{
		Dir:   r.Dir,
		Env:   r.Env,
		Files: files[:3],
		Sys:   &syscall.SysProcAttr{Setpgid: true},
	})
	if err != nil {
		files[3].Close()
		return 0, err
	}

	pid := process.Pid

	h.mu.Lock()
	h.exits[pid] = files[3]
	h.mu.Unlock()

	_ = process.Release()

	return pid, nil
}

// reap collects every exited child, as a subreaper must, and reports the exits of the commands it
// ran. It holds mu while it reaps, so that signal can't send to a pid reaped since it looked.
func (h *helper) reap() {
	h.mu.Lock()
	defer h.mu.Unlock()

	for {
		var status unix.WaitStatus

		pid, err := unix.Wait4(-1, &status, unix.WNOHANG, nil)
		if err != nil || pid <= 0 {
			return
		}

		file, ok := h.exits[pid]
		if !ok {
			continue
		}

		delete(h.exits, pid)

		code := status.ExitStatus()
		if status.Signaled() {
			code = api.SignalExit(status.Signal())
		}

		_ = seqpacket.Send(int(file.Fd()), exit{Code: code})
		file.Close()
	}
}

// signal sends `sig` to the process group of `pid`, a command the helper ran, unless the command
// has exited and its pid may have been reused.
func (h *helper) signal(pid int, sig unix.Signal) error {
	h.mu.Lock()
	defer h.mu.Unlock()

	if _, ok := h.exits[pid]; !ok {
		return fmt.Errorf("process %d has exited", pid)
	}

	return unix.Kill(-pid, sig)
}

// lookPath finds name on the PATH in env, the command's environment rather than the helper's.
func lookPath(name string, env []string) (string, error) {
	path := "/usr/local/bin:/usr/bin:/bin"

	for _, kv := range env {
		if value, ok := strings.CutPrefix(kv, "PATH="); ok {
			path = value
		}
	}

	notExecutable := ""

	for _, dir := range filepath.SplitList(path) {
		if dir == "" {
			dir = "."
		}

		candidate := filepath.Join(dir, name)

		info, err := os.Stat(candidate)
		if err != nil || info.IsDir() {
			continue
		}

		if info.Mode()&0o111 != 0 {
			return candidate, nil
		}

		notExecutable = cmp.Or(notExecutable, candidate)
	}

	if notExecutable != "" {
		return "", fmt.Errorf("%s: not executable (%w)", notExecutable, unix.EACCES)
	}

	return "", fmt.Errorf("%s: not found on PATH (%w)", name, unix.ENOENT)
}
