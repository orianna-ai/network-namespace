package unixsocket

import (
	"fmt"
	"net"
	"path/filepath"

	"golang.org/x/sys/unix"
)

// throughFolder calls `f` with a short path to `path`, through an open handle to its folder that
// stays open until `f` returns.
func throughFolder(path string, f func(short string) error) error {
	fd, err := unix.Open(filepath.Dir(path), unix.O_PATH|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return &net.OpError{Op: "open", Net: "unix", Err: fmt.Errorf("%s: %w", path, err)}
	}
	defer unix.Close(fd)

	return f(fmt.Sprintf("/proc/self/fd/%d/%s", fd, filepath.Base(path)))
}
