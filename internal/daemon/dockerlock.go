package daemon

import (
	"errors"
	"fmt"
	"io"
	"net/netip"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"
)

// dockerLock is an exclusive lock on the address a namespace's containers publish ports on, so no
// two namespaces publish on the same one. The kernel releases it when the daemon exits.
type dockerLock struct {
	// ip is the locked address.
	ip netip.Addr

	// file holds the lock until it's closed.
	file *os.File
}

// lockDockerIP locks `ip` for the namespace `name`, with a lock file in `dir`, or reports which
// namespace has it.
func lockDockerIP(dir string, ip netip.Addr, name string) (*dockerLock, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}

	file, err := os.OpenFile(
		filepath.Join(dir, "docker-"+ip.String()+".lock"),
		os.O_RDWR|os.O_CREATE,
		0o600,
	)
	if err != nil {
		return nil, err
	}

	if err := unix.Flock(int(file.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		holder, _ := io.ReadAll(file)
		file.Close()

		if !errors.Is(err, unix.EWOULDBLOCK) {
			return nil, fmt.Errorf("lock docker external_ip %s: %w", ip, err)
		}

		owner := "another namespace"
		if name := strings.TrimSpace(string(holder)); name != "" {
			owner = fmt.Sprintf("namespace %q", name)
		}

		return nil, fmt.Errorf(
			"docker external_ip %s is in use by %s: give each namespace its own",
			ip,
			owner,
		)
	}

	if err := file.Truncate(0); err == nil {
		_, _ = file.WriteAt([]byte(name+"\n"), 0)
	}

	return &dockerLock{ip: ip, file: file}, nil
}

// unlock releases the lock.
func (l *dockerLock) unlock() {
	_ = l.file.Close()
}
