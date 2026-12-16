package daemon

import (
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"strings"

	"github.com/gofrs/flock"
)

// ipLock reserves a host address for one namespace until it's unlocked or the daemon exits.
type ipLock struct {
	// ip is the reserved address.
	ip netip.Addr

	// file is the lock file, locked while the address is reserved.
	file *flock.Flock
}

// lockIP reserves `ip` for the namespace `name`, or says which namespace has it. A route to
// Docker reserves its external IP: Docker, not the daemon, binds the ports containers publish on
// it, so two namespaces sharing one would never see a bind fail. The lock is a file, IP.lock in
// `dir`, that holds the name of the namespace that has it.
func lockIP(dir string, ip netip.Addr, name string) (*ipLock, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}

	file := flock.New(filepath.Join(dir, ip.String()+".lock"))

	locked, err := file.TryLock()
	if err != nil || !locked {
		_ = file.Close()
	}

	if err != nil {
		return nil, fmt.Errorf("lock %s: %w", ip, err)
	}

	if !locked {
		return nil, fmt.Errorf("%s is in use by %s: give each namespace its own", ip, holder(file))
	}

	_ = os.WriteFile(file.Path(), []byte(name+"\n"), 0o600)

	return &ipLock{ip: ip, file: file}, nil
}

// holder names the namespace whose name is in the lock file `file`.
func holder(file *flock.Flock) string {
	data, _ := os.ReadFile(file.Path())
	if name := strings.TrimSpace(string(data)); name != "" {
		return fmt.Sprintf("namespace %q", name)
	}

	return "another namespace"
}

// unlock releases the address.
func (l *ipLock) unlock() {
	_ = l.file.Close()
}
