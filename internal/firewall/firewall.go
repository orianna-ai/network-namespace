//go:build linux

// Package firewall decides where connections commands inside open may go: which routes allow
// them, and where on the host they land.
package firewall

import (
	"bufio"
	"cmp"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"slices"
	"strings"
	"sync"

	"github.com/vishvananda/netlink"
	"golang.org/x/sys/unix"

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

	// IsHost reports whether an address is the host's, which a route to the internet doesn't
	// reach. It's asked on each connection a route to the internet would otherwise carry, so it
	// sees addresses the host gains later. If it's nil, no address can be shown not to be the
	// host's, so a route to the internet reaches nothing.
	IsHost func(address netip.Addr) (bool, error)

	// parseOnce parses the routes to the internet into internet, the first time they're needed.
	parseOnce sync.Once

	// internet are the routes to the internet, with their blocked ranges parsed.
	internet []internetRoute
}

// internetRoute is a route to the internet, as the policy checks connections against it.
type internetRoute struct {
	// port is the only port it reaches, or 0 for every port.
	port uint16

	// blocked are the ranges it doesn't reach.
	blocked []netip.Prefix
}

var (
	// nat64 and sixToFour are IPv6 ranges that carry an IPv4 address: in the last 32 bits, and in
	// the 32 bits after the first 16.
	nat64     = netip.MustParsePrefix("64:ff9b::/96")
	sixToFour = netip.MustParsePrefix("2002::/16")
)

// Target is where a connection a command inside opens to `destination` goes, or why it may not.
//
// A route to the host reaches the host's localhost through the gateway address. A route to the
// internet reaches any address but the host's own and those in its blocked_cidrs, which by default
// are every range that isn't on the internet. The host's DNS resolvers are reachable on port 53
// whichever ranges the routes block, so names resolve.
func (p *Policy) Target(destination netip.AddrPort) (netip.AddrPort, error) {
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

		return netip.AddrPortFrom(api.Localhost, port), nil

	case address == p.DNS && p.DNS.IsValid():
		return p.loopbackResolver(destination)

	case p.isResolver(destination):
		if !p.hasInternet() {
			return netip.AddrPort{}, fmt.Errorf(
				"%s is a DNS resolver, which needs a route to the internet",
				destination,
			)
		}

		return destination, nil

	default:
		if !p.reachesInternet(destination) {
			return netip.AddrPort{}, fmt.Errorf(
				"%s is on a port no route to the internet reaches, or in a range it blocks",
				destination,
			)
		}

		if err := p.checkNotHost(address); err != nil {
			return netip.AddrPort{}, fmt.Errorf("%s %w", destination, err)
		}

		return destination, nil
	}
}

// loopbackResolver is the host's resolver on a loopback address, which DNS queries to the DNS
// address inside go to.
func (p *Policy) loopbackResolver(destination netip.AddrPort) (netip.AddrPort, error) {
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
}

// isResolver reports whether `destination` is port 53 of one of the host's DNS resolvers. They're
// exempt from blocked_cidrs, as they're often in a blocked range, such as GCE's on 169.254.169.254
// or a cluster's on a private address, and without them no name would resolve.
func (p *Policy) isResolver(destination netip.AddrPort) bool {
	address := destination.Addr().Unmap()

	return destination.Port() == 53 && !address.IsLoopback() &&
		slices.Contains(p.Resolvers, address)
}

// embedded is the IPv4 address a NAT64 or 6to4 address carries, if `address` is one.
func embedded(address netip.Addr) (netip.Addr, bool) {
	switch bytes := address.As16(); {
	case nat64.Contains(address):
		return netip.AddrFrom4([4]byte(bytes[12:16])), true
	case sixToFour.Contains(address):
		return netip.AddrFrom4([4]byte(bytes[2:6])), true
	default:
		return netip.Addr{}, false
	}
}

// checkNotHost refuses `address` if it, or the IPv4 address it carries, is the host's, or if
// IsHost can't tell.
func (p *Policy) checkNotHost(address netip.Addr) error {
	if p.IsHost == nil {
		return errors.New("may be the host's own address: nothing can tell")
	}

	candidates := []netip.Addr{address}
	if ipv4, ok := embedded(address); ok {
		candidates = append(candidates, ipv4)
	}

	for _, candidate := range candidates {
		host, err := p.IsHost(candidate)
		if err != nil {
			return fmt.Errorf("may be the host's own address: %w", err)
		}

		if host {
			return errors.New("is the host's own address, which only a route to the host reaches")
		}
	}

	return nil
}

// externalPort is the host port a route to the host carries `port` inside to, if one does.
func (p *Policy) externalPort(port uint16) (uint16, bool) {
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
func (p *Policy) hasInternet() bool {
	return slices.ContainsFunc(
		p.Routes,
		func(route api.Route) bool { return route.ToInternet != nil },
	)
}

// reachesInternet reports whether a route to the internet reaches `destination`: on its port, and
// with neither its address nor the IPv4 address it carries in a range the route blocks.
func (p *Policy) reachesInternet(destination netip.AddrPort) bool {
	p.parseOnce.Do(p.parseInternet)

	addresses := []netip.Addr{destination.Addr().Unmap()}
	if ipv4, ok := embedded(addresses[0]); ok {
		addresses = append(addresses, ipv4)
	}

	return slices.ContainsFunc(p.internet, func(route internetRoute) bool {
		return (route.port == 0 || route.port == destination.Port()) &&
			!slices.ContainsFunc(addresses, route.blocks)
	})
}

// blocks reports whether the route blocks `address`.
func (r internetRoute) blocks(address netip.Addr) bool {
	return slices.ContainsFunc(r.blocked, func(p netip.Prefix) bool { return p.Contains(address) })
}

// parseInternet parses the routes to the internet into internet. A range that doesn't parse was
// refused when the route was added, so it's left out.
func (p *Policy) parseInternet() {
	for _, route := range p.Routes {
		if route.ToInternet == nil {
			continue
		}

		parsed := internetRoute{port: route.ToInternet.ExternalPort}

		for _, cidr := range route.ToInternet.BlockedCIDRs {
			if prefix, err := api.ParseCIDR(cidr); err == nil {
				parsed.blocked = append(parsed.blocked, prefix)
			}
		}

		p.internet = append(p.internet, parsed)
	}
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

// IsHost reports whether the host's kernel delivers packets for `address` to the host itself, as
// it does for the host's own addresses and for local routes that have no address.
func IsHost(address netip.Addr) (bool, error) {
	routes, err := netlink.RouteGet(address.AsSlice())
	if err != nil {
		return false, err
	}

	return slices.ContainsFunc(
		routes,
		func(route netlink.Route) bool { return route.Type == unix.RTN_LOCAL },
	), nil
}

// BlockedDomains are the DNS names the routes to the internet block.
func (p *Policy) BlockedDomains() []string {
	var domains []string

	for _, route := range p.Routes {
		if route.ToInternet != nil {
			domains = append(domains, route.ToInternet.BlockedDomains...)
		}
	}

	return domains
}
