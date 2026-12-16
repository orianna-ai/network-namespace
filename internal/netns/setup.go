//go:build linux

package netns

import (
	"fmt"
	"net"
	"os"

	"github.com/vishvananda/netlink"
	"golang.org/x/sys/unix"
)

// setupNetwork brings up loopback and a TAP device with a default route through the gateway, and
// returns the TAP device for the daemon to serve.
func setupNetwork(config helperConfig) (*os.File, error) {
	lo, err := netlink.LinkByName("lo")
	if err != nil {
		return nil, err
	}

	if err := netlink.LinkSetUp(lo); err != nil {
		return nil, fmt.Errorf("bring up lo: %w", err)
	}

	tap, err := openTap(config.TapName)
	if err != nil {
		return nil, err
	}

	link, err := netlink.LinkByName(config.TapName)
	if err != nil {
		tap.Close()
		return nil, err
	}

	steps := []func() error{
		func() error { return netlink.LinkSetMTU(link, config.MTU) },
		func() error {
			return netlink.AddrAdd(link, &netlink.Addr{IPNet: &net.IPNet{
				IP:   config.Address.Addr().AsSlice(),
				Mask: net.CIDRMask(config.Address.Bits(), 32),
			}})
		},
		func() error { return netlink.LinkSetUp(link) },
		func() error {
			return netlink.RouteAdd(
				&netlink.Route{LinkIndex: link.Attrs().Index, Gw: config.Gateway.AsSlice()},
			)
		},
	}
	for _, step := range steps {
		if err := step(); err != nil {
			tap.Close()
			return nil, fmt.Errorf("configure %s: %w", config.TapName, err)
		}
	}

	return tap, nil
}

// openTap creates the TAP device `name` and returns it open.
func openTap(name string) (*os.File, error) {
	fd, err := unix.Open("/dev/net/tun", unix.O_RDWR|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, fmt.Errorf("open /dev/net/tun: %w", err)
	}

	ifr, err := unix.NewIfreq(name)
	if err != nil {
		unix.Close(fd)
		return nil, err
	}

	ifr.SetUint16(unix.IFF_TAP | unix.IFF_NO_PI)

	if err := unix.IoctlIfreq(fd, unix.TUNSETIFF, ifr); err != nil {
		unix.Close(fd)
		return nil, fmt.Errorf("create %s: %w", name, err)
	}

	return os.NewFile(uintptr(fd), name), nil
}
