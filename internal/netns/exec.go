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
// commands it starts get none of the helper's, whether or not their files have capabilities. A
// caller who is root is root in the namespace's user namespace too, and the kernel gives root's
// commands every capability there on exec, as it does outside; they reach no further than the
// namespace.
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
// returns its pid. The exit socket stays open until reap writes the command's exit to it. The
// helper reaps its commands itself, so it releases the process once it has the pid; signal finds
// the command's process group by that pid.
func (h *helper) exec(r request, files []*os.File) (int, error) {
	defer seqpacket.CloseFiles(files[:3])

	process, err := start(r, files[:3])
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

// start starts the command `r` asks for on `stdio`, in a process group of its own. A command
// named without a slash is looked for on the PATH in its own environment.
func start(r request, stdio []*os.File) (*os.Process, error) {
	if len(r.Command) == 0 {
		return nil, errors.New("no command")
	}

	path := r.Command[0]
	if filepath.Base(path) == path {
		found, err := lookPath(path, r.Env, r.Dir)
		if err != nil {
			return nil, err
		}

		path = found
	}

	return os.StartProcess(path, r.Command, &os.ProcAttr{
		Dir:   r.Dir,
		Env:   r.Env,
		Files: stdio,
		Sys:   &syscall.SysProcAttr{Setpgid: true},
	})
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

// defaultPath is the PATH a command whose environment sets none is looked for on.
const defaultPath = "/usr/local/bin:/usr/bin:/bin"

// lookPath finds `name` on the PATH in `env`, the command's environment rather than the helper's.
// An empty or relative PATH entry is taken from `dir`, the directory the command runs in.
func lookPath(name string, env []string, dir string) (string, error) {
	path := defaultPath

	for _, kv := range env {
		if value, ok := strings.CutPrefix(kv, "PATH="); ok {
			path = value
		}
	}

	notExecutable := ""

	for _, entry := range filepath.SplitList(path) {
		if !filepath.IsAbs(entry) {
			entry = filepath.Join(dir, entry)
		}

		candidate := filepath.Join(entry, name)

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
