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

// start starts the command `r` asks for on `stdio`, in a process group of its own. A command
// named without a slash is looked for on the PATH in its own environment. If it can't start
// because its working directory can't be reached, the error says so: Go would name the command.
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

	process, err := os.StartProcess(path, r.Command, &os.ProcAttr{
		Dir:   r.Dir,
		Env:   r.Env,
		Files: stdio,
		Sys:   &syscall.SysProcAttr{Setpgid: true},
	})
	if err != nil && r.Dir != "" {
		if dirErr := unix.Access(r.Dir, unix.X_OK); dirErr != nil {
			return nil, fmt.Errorf("working directory %s: %w", r.Dir, dirErr)
		}
	}

	return process, err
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
