// Package firewall decides where connections commands inside open may go: which routes allow
// them, and where on the host they land.
package firewall

import (
	"bufio"
	"cmp"
	"fmt"
	"net/netip"
	"os"
	"slices"
	"strings"

	"github.com/orianna-ai/network-namespace/internal/api"
)

// Policy is where a namespace's command may connect.
type Policy struct {
	// Routes are the namespace's routes; those to the internet and the host decide where commands
	// may connect.
	Routes []api.Route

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
// are never reachable. A route to the internet allows the host's DNS resolvers on port 53 whatever
// its ports, so names still resolve.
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

	case destination.Port() == 53 && slices.Contains(p.Resolvers, address):
		if !slices.ContainsFunc(
			p.Routes,
			func(route api.Route) bool { return route.ToInternet != nil },
		) {
			return netip.AddrPort{}, fmt.Errorf(
				"%s is a DNS resolver, which needs a route to the internet",
				destination,
			)
		}

		return destination, nil

	case address.IsGlobalUnicast() && !address.IsPrivate() && !cgnat.Contains(address):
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

// internetPort reports whether a route to the internet reaches `port`.
func (p Policy) internetPort(port uint16) bool {
	return slices.ContainsFunc(p.Routes, func(route api.Route) bool {
		return route.ToInternet != nil &&
			(route.ToInternet.ExternalPort == 0 || route.ToInternet.ExternalPort == port)
	})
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
