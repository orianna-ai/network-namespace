// Package firewall decides where connections commands inside open may go: which routes allow
// them, and where on the host they land.
package firewall

import (
	"bufio"
	"cmp"
	"fmt"
	"net"
	"net/netip"
	"os"
	"slices"
	"strings"

	"github.com/c-robinson/iplib/v2"
	"github.com/c-robinson/iplib/v2/iana"

	"github.com/orianna-ai/network-namespace/internal/api"
)

// Policy is where a namespace's command may connect.
type Policy struct {
	// Routes are the namespace's routes; those to the internet and the host decide where commands
	// may connect.
	Routes []api.Route

	// Gateway is the namespace's gateway address. It reaches the host's localhost.
	Gateway netip.Addr

	// Localhost is the address the namespace sends connections to 127.0.0.1 to when nothing
	// inside listens on their port. It reaches the host's localhost.
	Localhost netip.Addr

	// DNS is the address the namespace sends DNS queries to when the host's resolver is on a
	// loopback address, which inside would be the namespace's own. It reaches the first resolver
	// on a loopback address.
	DNS netip.Addr

	// Resolvers are the host's DNS resolvers, which may be on a private network or loopback.
	Resolvers []netip.Addr

	// HostAddresses are the addresses on the host's interfaces, which a route to the internet
	// doesn't reach.
	HostAddresses []netip.Addr
}

var (
	loopback = netip.AddrFrom4([4]byte{127, 0, 0, 1})

	// nat64 and sixToFour are IPv6 ranges that carry an IPv4 address: in the last 32 bits, and in
	// the 32 bits after the first 16.
	nat64     = netip.MustParsePrefix("64:ff9b::/96")
	sixToFour = netip.MustParsePrefix("2002::/16")
)

// Target is where a connection a command inside opens to `destination` goes, or why it may not.
//
// A route to the host reaches the host's localhost through the gateway address. A route to the
// internet reaches public addresses, and the host's DNS resolvers on port 53 whichever ports it
// allows, so names still resolve. Nothing else is reachable: not private, link-local, loopback or
// other special-purpose addresses, such as the pod network and the cloud's metadata server, and
// not the host's own addresses.
func (p Policy) Target(destination netip.AddrPort) (netip.AddrPort, error) {
	address := destination.Addr().Unmap()

	switch {
	case address == p.Gateway || address == p.Localhost:
		port, ok := p.externalPort(destination.Port())
		if !ok {
			return netip.AddrPort{}, fmt.Errorf(
				"%s is the host, on a port no route reaches",
				destination,
			)
		}

		return netip.AddrPortFrom(loopback, port), nil

	case address == p.DNS && p.DNS.IsValid():
		i := slices.IndexFunc(p.Resolvers, netip.Addr.IsLoopback)
		if destination.Port() != 53 || i < 0 {
			return netip.AddrPort{}, fmt.Errorf("%s is no DNS resolver", destination)
		}

		if !p.hasInternet() {
			return netip.AddrPort{}, fmt.Errorf(
				"%s is the host's DNS resolver, which needs a route to the internet",
				destination,
			)
		}

		return netip.AddrPortFrom(p.Resolvers[i], 53), nil

	case destination.Port() == 53 && !address.IsLoopback() &&
		slices.Contains(p.Resolvers, address):
		if !p.hasInternet() {
			return netip.AddrPort{}, fmt.Errorf(
				"%s is a DNS resolver, which needs a route to the internet",
				destination,
			)
		}

		return destination, nil

	case slices.Contains(p.HostAddresses, address):
		return netip.AddrPort{}, fmt.Errorf(
			"%s is the host's own address, which only a route to the host reaches",
			destination,
		)

	case p.public(address):
		if !p.internetPort(destination.Port()) {
			return netip.AddrPort{}, fmt.Errorf(
				"%s is on the internet, on a port no route reaches",
				destination,
			)
		}

		return destination, nil

	default:
		return netip.AddrPort{}, fmt.Errorf(
			"%s is on a private network, which no route reaches",
			destination,
		)
	}
}

// public reports whether `address` is on the internet: a unicast address that IANA's
// special-purpose registry doesn't mark as only reachable locally. An IPv6 address that carries an
// IPv4 address is public if the IPv4 address is, and isn't one of the host's own.
func (p Policy) public(address netip.Addr) bool {
	address = address.Unmap()
	if !address.IsGlobalUnicast() ||
		!iana.IsGlobal(iplib.NewNet(address.AsSlice(), address.BitLen())) {
		return false
	}

	var embedded []byte

	switch bytes := address.As16(); {
	case nat64.Contains(address):
		embedded = bytes[12:16]
	case sixToFour.Contains(address):
		embedded = bytes[2:6]
	default:
		return true
	}

	ipv4 := netip.AddrFrom4([4]byte(embedded))

	return !slices.Contains(p.HostAddresses, ipv4) && p.public(ipv4)
}

// externalPort is the host port a route to the host carries `port` inside to, if one does.
func (p Policy) externalPort(port uint16) (uint16, bool) {
	for _, route := range p.Routes {
		if route.ToHost == nil {
			continue
		}

		if route.ToHost.InternalPort == 0 || route.ToHost.InternalPort == port {
			return cmp.Or(route.ToHost.ExternalPort, port), true
		}
	}

	return 0, false
}

// hasInternet reports whether a route to the internet reaches any port.
func (p Policy) hasInternet() bool {
	return slices.ContainsFunc(
		p.Routes,
		func(route api.Route) bool { return route.ToInternet != nil },
	)
}

// internetPort reports whether a route to the internet reaches `port`.
func (p Policy) internetPort(port uint16) bool {
	return slices.ContainsFunc(p.Routes, func(route api.Route) bool {
		return route.ToInternet != nil &&
			(route.ToInternet.ExternalPort == 0 || route.ToInternet.ExternalPort == port)
	})
}

// Resolvers lists the nameservers in the resolv.conf at `path`, loopback ones included.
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

// HostAddresses lists the addresses on the host's interfaces.
func HostAddresses() ([]netip.Addr, error) {
	addresses, err := net.InterfaceAddrs()
	if err != nil {
		return nil, err
	}

	var result []netip.Addr

	for _, address := range addresses {
		if prefix, err := netip.ParsePrefix(address.String()); err == nil {
			result = append(result, prefix.Addr().Unmap())
		}
	}

	return result, nil
}
