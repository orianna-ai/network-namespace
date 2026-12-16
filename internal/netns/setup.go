//go:build linux

package netns

import (
	"fmt"
	"net"
	"os"

	"github.com/vishvananda/netlink"
	"github.com/vishvananda/netlink/nl"
	"golang.org/x/sys/unix"
)

// routeLocalnet is IPV4_DEVCONF_ROUTE_LOCALNET, the index of route_localnet in a device's IPv4
// settings.
const routeLocalnet = 26

// setupNetwork brings up loopback and a TAP device with a default route through the gateway, and
// returns the TAP device for the daemon to serve.
func setupNetwork(options Options) (*os.File, error) {
	lo, err := netlink.LinkByName("lo")
	if err != nil {
		return nil, err
	}

	if err := netlink.LinkSetUp(lo); err != nil {
		return nil, fmt.Errorf("bring up lo: %w", err)
	}

	tap, err := openTap(tapName)
	if err != nil {
		return nil, err
	}

	link, err := netlink.LinkByName(tapName)
	if err != nil {
		tap.Close()
		return nil, err
	}

	steps := []func() error{
		func() error { return netlink.LinkSetMTU(link, options.MTU) },
		func() error {
			return netlink.AddrAdd(link, &netlink.Addr{IPNet: &net.IPNet{
				IP:   options.Address.Addr().AsSlice(),
				Mask: net.CIDRMask(options.Address.Bits(), 32),
			}})
		},
		func() error { return netlink.LinkSetUp(link) },
		func() error {
			return netlink.RouteAdd(
				&netlink.Route{LinkIndex: link.Attrs().Index, Gw: options.Gateway.AsSlice()},
			)
		},
	}
	for _, step := range steps {
		if err := step(); err != nil {
			tap.Close()
			return nil, fmt.Errorf("configure %s: %w", tapName, err)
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

// setRouteLocalnet lets packets from 127.0.0.1 leave through the device `name`, and their replies
// come back, or stops them. It sets the device's own route_localnet over netlink, because
// /proc/sys is read-only in containers such as Kubernetes pods.
func setRouteLocalnet(name string, on bool) error {
	link, err := netlink.LinkByName(name)
	if err != nil {
		return fmt.Errorf("route loopback addresses: %w", err)
	}

	var value uint32
	if on {
		value = 1
	}

	request := nl.NewNetlinkRequest(unix.RTM_SETLINK, unix.NLM_F_ACK)

	message := nl.NewIfInfomsg(unix.AF_UNSPEC)
	message.Index = int32(link.Attrs().Index)
	request.AddData(message)

	spec := nl.NewRtAttr(unix.IFLA_AF_SPEC, nil)
	spec.AddRtAttr(unix.AF_INET, nil).
		AddRtAttr(unix.IFLA_INET_CONF, nil).
		AddRtAttr(routeLocalnet, nl.Uint32Attr(value))
	request.AddData(spec)

	if _, err := request.Execute(unix.NETLINK_ROUTE, 0); err != nil {
		return fmt.Errorf("route loopback addresses through %s: %w", name, err)
	}

	return nil
}
