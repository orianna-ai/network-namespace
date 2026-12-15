// Package egress decides where a namespace's command may connect.
package egress

import (
	"bufio"
	"fmt"
	"net/netip"
	"os"
	"slices"
	"strings"

	"github.com/orianna-ai/network-namespace/internal/api"
)

// Policy is where a namespace's command may connect.
type Policy struct {
	// Rules are the namespace's egress rules.
	Rules []api.EgressRule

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
// are never reachable. A rule to the internet allows the host's DNS resolvers on port 53 whatever
// its ports, so names still resolve.
func (p Policy) Target(destination netip.AddrPort) (netip.AddrPort, error) {
	address := destination.Addr().Unmap()

	switch {
	case address == p.Gateway || address == p.Localhost:
		port, ok := p.externalPort(api.Host, destination.Port())
		if !ok {
			return netip.AddrPort{}, fmt.Errorf("%s is the host, on a port no egress rule allows", destination)
		}

		return netip.AddrPortFrom(loopback, port), nil

	case destination.Port() == 53 && slices.Contains(p.Resolvers, address):
		if !slices.ContainsFunc(p.Rules, func(rule api.EgressRule) bool { return rule.HasPeer(api.Internet) }) {
			return netip.AddrPort{}, fmt.Errorf("%s is a DNS resolver, which needs egress to the internet", destination)
		}

		return destination, nil

	case address.IsGlobalUnicast() && !address.IsPrivate() && !cgnat.Contains(address):
		if _, ok := p.externalPort(api.Internet, destination.Port()); !ok {
			return netip.AddrPort{}, fmt.Errorf("%s is on the internet, on a port no egress rule allows", destination)
		}

		return destination, nil

	default:
		return netip.AddrPort{}, fmt.Errorf("%s is on a private network, which egress never reaches", destination)
	}
}

// externalPort is the port a rule to a peer of the kind `kind` carries `port` to, if one allows it.
func (p Policy) externalPort(kind string, port uint16) (uint16, bool) {
	for _, rule := range p.Rules {
		if !rule.HasPeer(kind) {
			continue
		}

		if len(rule.Ports) == 0 {
			return port, true
		}

		for _, mapping := range rule.Ports {
			if mapping.InternalPort == port {
				if mapping.ExternalPort != 0 {
					return mapping.ExternalPort, true
				}

				return port, true
			}
		}
	}

	return 0, false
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
