package client

import (
	"context"
	"errors"
	"io/fs"
	"net/netip"
	"os"
	"os/exec"
	"syscall"

	"github.com/orianna-ai/network-namespace/internal/api"
	"github.com/orianna-ai/network-namespace/internal/shim"
)

// RunCommand is the hidden command exec becomes on macOS, with the library loaded: it runs the
// command through the library's execve, which keeps the library in it even when it's a shell
// under /bin, which macOS strips DYLD_ variables from.
const RunCommand = "__run"

// Exec becomes `command`, in the namespace: it runs RunCommand with the library loaded, which
// runs `command` in the same process, so the command exits, and takes signals, as exec. It returns
// only if that fails. If the command isn't found or can't be run, the error is a [*StartError].
func (c *Client) Exec(ctx context.Context, command []string) (int, error) {
	namespace, err := c.Get(ctx)
	if err != nil {
		return 0, err
	}

	path, err := exec.LookPath(command[0])
	if err != nil {
		return 0, startError(err)
	}

	library, err := shim.LibraryPath(c.dir.Root())
	if err != nil {
		return 0, err
	}

	self, err := os.Executable()
	if err != nil {
		return 0, err
	}

	ip, err := netip.ParseAddr(namespace.Status.IP)
	if err != nil {
		return 0, err
	}

	env := shim.Env(os.Environ(), shim.Namespace{
		Name:       c.name,
		LoopbackIP: ip,
		Dir:        namespace.Status.Dir,
	}, library)
	env = api.CommandEnv(env, c.name, dockerPort(namespace))

	return 0, syscall.Exec(self, append([]string{self, RunCommand, path}, command...), env)
}

// dockerPort is the port `namespace` serves the Docker API on inside, or 0 without a route to
// Docker.
func dockerPort(namespace api.Namespace) uint16 {
	if route := namespace.ToDocker(); route != nil {
		return route.InternalPort
	}

	return 0
}

// Run becomes the program at `path`, with `argv`. It returns only if that fails, and says why.
func Run(path string, argv []string) *StartError {
	return startError(syscall.Exec(path, argv, os.Environ()))
}

// startError is `err`, why a command didn't start, with the code exec exits with for it.
func startError(err error) *StartError {
	code := api.ExitFailure

	switch {
	case errors.Is(err, exec.ErrNotFound), errors.Is(err, fs.ErrNotExist):
		code = api.ExitNotFound
	case errors.Is(err, fs.ErrPermission), errors.Is(err, syscall.ENOEXEC),
		errors.Is(err, syscall.EISDIR):
		code = api.ExitCannotRun
	}

	return &StartError{Code: code, Message: err.Error()}
}
