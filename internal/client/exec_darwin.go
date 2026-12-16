package client

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"syscall"

	"github.com/orianna-ai/network-namespace/internal/api"
	"github.com/orianna-ai/network-namespace/internal/shim"
)

// ExecCommand is the hidden command exec becomes on macOS, with the shim loaded, to run a command
// through the shim's execve, so it keeps the shim even when it is a shell under /bin.
const ExecCommand = "__exec"

// Exec replaces this program with `command`, in the namespace: it runs ExecCommand with the shim
// loaded, which runs `command`. It returns only if that fails. If the command isn't found or can't
// be run, the error is a [*StartError].
func (c *Client) Exec(ctx context.Context, command []string) (int, error) {
	namespace, err := c.Get(ctx)
	if err != nil {
		return 0, err
	}

	path, err := exec.LookPath(command[0])
	if err != nil {
		return 0, startError(err)
	}

	shimPath, err := shim.LibraryPath(c.root)
	if err != nil {
		return 0, err
	}

	self, err := os.Executable()
	if err != nil {
		return 0, err
	}

	env := shim.WithEnv(
		os.Environ(),
		c.name,
		namespace.Status.Address,
		namespace.Status.Dir,
		shimPath,
	)

	argv := append([]string{self, ExecCommand, path}, command...)

	return 0, syscall.Exec(self, argv, env)
}

// Run replaces this program with the program at `path`, with `argv`. It returns only if that
// fails, and says why.
func Run(path string, argv []string) *StartError {
	return startError(syscall.Exec(path, argv, os.Environ()))
}

// startError is `err`, why a command didn't start, with the code exec exits with: 127 if it
// wasn't found, 126 if it couldn't be run, and 125 otherwise, as api names them.
func startError(err error) *StartError {
	code := api.ExitFailure

	switch {
	case errors.Is(err, exec.ErrNotFound), errors.Is(err, fs.ErrNotExist):
		code = api.ExitNotFound
	case errors.Is(err, fs.ErrPermission), errors.Is(err, syscall.ENOEXEC),
		errors.Is(err, syscall.EISDIR):
		code = api.ExitCannotRun
	}

	return &StartError{Code: code, Message: fmt.Sprint(err)}
}
