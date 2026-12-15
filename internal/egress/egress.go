// Package egress decides where a namespace's command may connect.
package egress

import (
	"bufio"
	"fmt"
	"net/netip"
	"os"
	"slices"
	"strings"
)

// The destinations egress can allow.
const (
	// Internet is public addresses, and the host's DNS resolvers.
	Internet = "internet"

	// Host is the host's localhost, at the namespace's gateway address.
	Host = "host"
)

// Policy is where a namespace's command may connect.
type Policy struct {
	// Internet allows public addresses, and the DNS resolvers on port 53.
	Internet bool

	// Host allows the gateway, which reaches the host's localhost.
	Host bool

	// Gateway is the namespace's gateway address, and Localhost the address the namespace sends
	// connections to 127.0.0.1 to when nothing inside listens on their port. Both reach the host's
	// localhost.
	Gateway   netip.Addr
	Localhost netip.Addr

	// Resolvers are the host's DNS resolvers, which may be on a private network.
	Resolvers []netip.Addr
}

var (
	loopback = netip.AddrFrom4([4]byte{127, 0, 0, 1})
	cgnat    = netip.MustParsePrefix("100.64.0.0/10")
)

// Target is where a connection the command opened to `destination` goes, or why it may not.
// Private, link-local and loopback addresses, like the pod network and the cloud's metadata server,
// are never reachable.
func (p Policy) Target(destination netip.AddrPort) (netip.AddrPort, error) {
	address := destination.Addr().Unmap()

	switch {
	case address == p.Gateway || address == p.Localhost:
		if !p.Host {
			return netip.AddrPort{}, fmt.Errorf("%s is the host, which needs --egress %s", destination, Host)
		}

		return netip.AddrPortFrom(loopback, destination.Port()), nil

	case destination.Port() == 53 && slices.Contains(p.Resolvers, address):
		if !p.Internet {
			return netip.AddrPort{}, fmt.Errorf("%s is a DNS resolver, which needs --egress %s", destination, Internet)
		}

		return destination, nil

	case address.IsGlobalUnicast() && !address.IsPrivate() && !cgnat.Contains(address):
		if !p.Internet {
			return netip.AddrPort{}, fmt.Errorf("%s is on the internet, which needs --egress %s", destination, Internet)
		}

		return destination, nil

	default:
		return netip.AddrPort{}, fmt.Errorf("%s is on a private network, which egress never reaches", destination)
	}
}

// Resolvers lists the nameservers in the resolv.conf at `path`.
func Resolvers(path string) []netip.Addr {
	file, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer file.Close()

	var resolvers []netip.Addr

	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		fields := strings.Fields(scanner.Text())
		if len(fields) == 2 && fields[0] == "nameserver" {
			if address, err := netip.ParseAddr(fields[1]); err == nil {
				resolvers = append(resolvers, address.Unmap())
			}
		}
	}

	return resolvers
}
