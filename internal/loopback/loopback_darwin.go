// Package loopback finds and reserves a namespace's address on macOS: one of the loopback
// addresses lo0 has besides 127.0.0.1, which scripts/macos-loopback-aliases.sh adds. It also tells
// whether something is bound to a port of one.
package loopback

import (
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"slices"

	"github.com/gofrs/flock"
	"golang.org/x/sys/unix"

	"github.com/orianna-ai/network-namespace/internal/paths"
)

// localhost is the host's own loopback address, which no namespace takes.
var localhost = netip.AddrFrom4([4]byte{127, 0, 0, 1})

// ErrNoAlias is returned when every lo0 alias is another namespace's, or lo0 has none.
var ErrNoAlias = errors.New("no free loopback alias: add more with " +
	"sudo scripts/macos-loopback-aliases.sh")

// errTaken is returned when another namespace holds an alias.
var errTaken = errors.New("another namespace holds it")

// Aliases lists lo0's IPv4 addresses besides 127.0.0.1, in order.
func Aliases() ([]netip.Addr, error) {
	lo0, err := net.InterfaceByName("lo0")
	if err != nil {
		return nil, err
	}

	addrs, err := lo0.Addrs()
	if err != nil {
		return nil, err
	}

	return aliases(addrs), nil
}

// aliases are the IPv4 loopback addresses among `addrs` besides 127.0.0.1, in order.
func aliases(addrs []net.Addr) []netip.Addr {
	var result []netip.Addr

	for _, addr := range addrs {
		prefix, err := netip.ParsePrefix(addr.String())
		if err != nil {
			continue
		}

		if ip := prefix.Addr(); ip.Is4() && ip.IsLoopback() && ip != localhost {
			result = append(result, ip)
		}
	}

	slices.SortFunc(result, netip.Addr.Compare)

	return result
}

// Reserve takes the first lo0 alias no other namespace in `root` holds, and returns it with the
// lock that holds it, which the namespace keeps until it ends. The lock is the file
// paths.IPLockFile names, the one a route to Docker takes for its external IP.
func Reserve(root string) (netip.Addr, *flock.Flock, error) {
	ips, err := Aliases()
	if err != nil {
		return netip.Addr{}, nil, err
	}

	for _, ip := range ips {
		lock, err := tryLock(root, ip)
		if err == nil {
			return ip, lock, nil
		}

		if !errors.Is(err, errTaken) {
			return netip.Addr{}, nil, err
		}
	}

	return netip.Addr{}, nil, ErrNoAlias
}

// tryLock locks `ip` for a namespace in `root`, or returns errTaken if another holds it.
func tryLock(root string, ip netip.Addr) (*flock.Flock, error) {
	if err := os.MkdirAll(paths.IPDir(root, ip.String()), 0o700); err != nil {
		return nil, err
	}

	lock := flock.New(paths.IPLockFile(root, ip.String()))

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

// IsBound reports whether a socket of `socketType`, unix.SOCK_STREAM or unix.SOCK_DGRAM, is bound
// to `address` itself, rather than to every address. It asks the kernel to bind another there
// with SO_REUSEADDR, which only a socket bound to that address and port refuses.
func IsBound(address netip.AddrPort, socketType int) bool {
	fd, err := unix.Socket(unix.AF_INET, socketType, 0)
	if err != nil {
		return false
	}
	defer unix.Close(fd)

	if err := unix.SetsockoptInt(fd, unix.SOL_SOCKET, unix.SO_REUSEADDR, 1); err != nil {
		return false
	}

	err = unix.Bind(fd, &unix.SockaddrInet4{Port: int(address.Port()), Addr: address.Addr().As4()})

	return errors.Is(err, unix.EADDRINUSE)
}
