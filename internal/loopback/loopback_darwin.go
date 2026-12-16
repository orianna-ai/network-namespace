// Package loopback reserves a namespace's address on macOS, one of the loopback addresses lo0 has
// besides 127.0.0.1, and finds what listens on it.
package loopback

import (
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"slices"

	"github.com/gofrs/flock"
	"golang.org/x/sys/unix"
)

// localhost is the host's own loopback address, which no namespace takes.
var localhost = netip.AddrFrom4([4]byte{127, 0, 0, 1})

// ErrNoAddress is returned when every loopback address lo0 has is another namespace's.
var ErrNoAddress = errors.New("no free loopback address")

// Aliases lists the IPv4 loopback addresses lo0 has besides 127.0.0.1, in order.
func Aliases() ([]netip.Addr, error) {
	lo0, err := net.InterfaceByName("lo0")
	if err != nil {
		return nil, err
	}

	addrs, err := lo0.Addrs()
	if err != nil {
		return nil, err
	}

	var aliases []netip.Addr

	for _, addr := range addrs {
		prefix, err := netip.ParsePrefix(addr.String())
		if err != nil {
			continue
		}

		if ip := prefix.Addr(); ip.Is4() && ip.IsLoopback() && ip != localhost {
			aliases = append(aliases, ip)
		}
	}

	slices.SortFunc(aliases, netip.Addr.Compare)

	return aliases, nil
}

// lockDir holds a lock for each alias a namespace holds. It's the machine's, not a home folder's,
// as every user's namespaces share lo0.
const lockDir = "/tmp/network-namespace/loopback-ip-locks"

// Reserve takes the first loopback alias no other namespace holds, and returns it with the lock
// that holds it, which the namespace keeps until it ends.
func Reserve() (netip.Addr, *flock.Flock, error) {
	aliases, err := Aliases()
	if err != nil {
		return netip.Addr{}, nil, err
	}

	for _, ip := range aliases {
		lock, err := tryLock(ip)
		if err == nil {
			return ip, lock, nil
		}

		if !errors.Is(err, errTaken) {
			return netip.Addr{}, nil, err
		}
	}

	return netip.Addr{}, nil, fmt.Errorf(
		"%w: lo0 has %d aliases, all taken; add more with "+
			"sudo ifconfig lo0 alias 127.0.0.%d up",
		ErrNoAddress,
		len(aliases),
		len(aliases)+2,
	)
}

// errTaken is returned when another namespace holds an alias.
var errTaken = errors.New("another namespace holds it")

// tryLock locks `ip` for a namespace, or returns errTaken if another holds it.
func tryLock(ip netip.Addr) (*flock.Flock, error) {
	if err := os.MkdirAll(lockDir, 0o700); err != nil {
		return nil, err
	}

	lock := flock.New(filepath.Join(lockDir, ip.String()+".lock"))

	locked, err := lock.TryLock()
	if err != nil {
		return nil, fmt.Errorf("lock %s: %w", ip, err)
	}

	if !locked {
		_ = lock.Close()
		return nil, errTaken
	}

	return lock, nil
}

// IsBound reports whether a socket of `typ`, unix.SOCK_STREAM or unix.SOCK_DGRAM, is bound to
// `ip` and `port` itself, rather than to every address. It asks the kernel to bind another there
// with SO_REUSEADDR, which only a socket bound to that address and port refuses.
func IsBound(ip netip.Addr, port uint16, typ int) bool {
	fd, err := unix.Socket(unix.AF_INET, typ, 0)
	if err != nil {
		return false
	}
	defer unix.Close(fd)

	if err := unix.SetsockoptInt(fd, unix.SOL_SOCKET, unix.SO_REUSEADDR, 1); err != nil {
		return false
	}

	err = unix.Bind(fd, &unix.SockaddrInet4{Port: int(port), Addr: ip.As4()})

	return errors.Is(err, unix.EADDRINUSE)
}
