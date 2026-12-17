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
	"github.com/orianna-ai/network-namespace/internal/dnsfilter"
)

// Policy is where a namespace's command may connect. The namespace has only IPv4, so every
// destination is an IPv4 address.
type Policy struct {
	// Routes are the routes the namespace runs, with every value filled in. Those to the internet
	// and the host decide where commands may connect.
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

	// Resolvers are the host's DNS resolvers, as its resolv.conf lists them, which may be on a
	// private network or loopback. Queries to them on port 53 are exempt from the routes'
	// blocked_cidrs and --external-port, and from the host-address check.
	Resolvers []netip.Addr

	// IsHost reports whether an address is the host's, which a route to the internet doesn't
	// reach. It's asked on each connection a route to the internet would otherwise carry, so it
	// sees addresses the host gains later. If it's nil, no address can be shown not to be the
	// host's, so a route to the internet reaches nothing.
	IsHost func(address netip.Addr) (bool, error)

	// IsForwarded reports whether another namespace's from_host route listens on `port` of the
	// host's 127.0.0.1, which no route to the host reaches, so one namespace can't reach another's
	// commands. It's asked on each connection a route to the host would otherwise carry, so it sees
	// ports forwarded later. If it's nil, no port is another namespace's.
	IsForwarded func(port uint16) (bool, error)

	// parseOnce parses the routes to the internet into internet and blockedDomains, the first
	// time either is needed, rather than for each connection or DNS query.
	parseOnce sync.Once

	// internet are the routes to the internet, with their blocked ranges parsed.
	internet []internetRoute

	// blockedDomains are the DNS names the routes to the internet block.
	blockedDomains []string
}

// internetRoute is a route to the internet, as the policy checks connections against it.
type internetRoute struct {
	// port is the only port it reaches, or 0 for every port.
	port uint16

	// blocked are the ranges it doesn't reach.
	blocked []netip.Prefix
}

// Target is where a connection a command inside opens over `network`, "tcp" or "udp", to
// `destination` goes, or why it may not.
//
// A route to the host reaches the host's localhost through the gateway address, and through the
// Localhost address the localhost fallback sends connections to, but for the TCP ports other
// namespaces forward from it. A route to the internet reaches
// any address but the host's own and those in its blocked_cidrs, which by default are every range
// that isn't on the internet. Any route to the internet reaches the host's DNS resolvers, and the
// DNS address that stands for a loopback one, on port 53 whatever its --external-port, whichever
// ranges it blocks, and even if a resolver is the host's own address, so names resolve.
func (p *Policy) Target(network string, destination netip.AddrPort) (netip.AddrPort, error) {
	address := destination.Addr()

	switch {
	case address == p.Gateway || address == p.Localhost:
		return p.host(network, destination)

	case address == p.DNS || p.isResolver(destination):
		return p.resolver(destination)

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

// host is where a connection over `network` to `destination`, the gateway or Localhost address,
// goes: to the host port a route to the host carries its port to, unless it's TCP and another
// namespace forwards that port, as from_host routes forward TCP only.
func (p *Policy) host(network string, destination netip.AddrPort) (netip.AddrPort, error) {
	port, ok := p.externalPort(destination.Port())
	if !ok {
		return netip.AddrPort{}, fmt.Errorf(
			"%s is the host, on a port no route reaches",
			destination,
		)
	}

	if err := p.checkNotForwarded(network, port); err != nil {
		return netip.AddrPort{}, fmt.Errorf("%s is the host's port %d, which %w", destination, port,
			err)
	}

	return netip.AddrPortFrom(api.Localhost, port), nil
}

// checkNotForwarded refuses the host's TCP `port` if another namespace forwards it, or if
// IsForwarded can't tell. Any other network's port is no namespace's.
func (p *Policy) checkNotForwarded(network string, port uint16) error {
	if network != "tcp" || p.IsForwarded == nil {
		return nil
	}

	forwarded, err := p.IsForwarded(port)
	if err != nil {
		return fmt.Errorf("may be another namespace's: %w", err)
	}

	if forwarded {
		return errors.New("another namespace forwards with a from_host route")
	}

	return nil
}

// resolver is where a DNS query to `destination`, the DNS address or a resolver, goes: to the
// first loopback resolver for the DNS address, and to the resolver itself otherwise.
func (p *Policy) resolver(destination netip.AddrPort) (netip.AddrPort, error) {
	if !p.hasInternet() {
		return netip.AddrPort{}, fmt.Errorf(
			"%s is a DNS resolver, which needs a route to the internet",
			destination,
		)
	}

	if destination.Addr() != p.DNS {
		return destination, nil
	}

	i := slices.IndexFunc(p.Resolvers, netip.Addr.IsLoopback)
	if destination.Port() != dnsfilter.Port || i < 0 {
		return netip.AddrPort{}, fmt.Errorf("%s is no DNS resolver", destination)
	}

	return netip.AddrPortFrom(p.Resolvers[i], dnsfilter.Port), nil
}

// isResolver reports whether `destination` is port 53 of one of the host's DNS resolvers. They're
// exempt from blocked_cidrs, as they're often in a blocked range, such as GCE's on 169.254.169.254
// or a cluster's on a private address, and without them no name would resolve.
func (p *Policy) isResolver(destination netip.AddrPort) bool {
	return destination.Port() == dnsfilter.Port && slices.Contains(p.Resolvers, destination.Addr())
}

// checkNotHost refuses `address` if it's the host's, or if IsHost can't tell.
func (p *Policy) checkNotHost(address netip.Addr) error {
	if p.IsHost == nil {
		return errors.New("may be the host's own address: nothing can tell")
	}

	host, err := p.IsHost(address)
	if err != nil {
		return fmt.Errorf("may be the host's own address: %w", err)
	}

	if host {
		return errors.New("is the host's own address, which only a route to the host reaches")
	}

	return nil
}

// externalPort is the host port a route to the host carries `port` inside to, if one does. A route
// for `port` comes before a route for every port.
func (p *Policy) externalPort(port uint16) (uint16, bool) {
	everyPort := false

	for _, route := range p.Routes {
		switch {
		case route.ToHost == nil:
		case route.ToHost.InternalPort == port:
			return cmp.Or(route.ToHost.ExternalPort, port), true
		case route.ToHost.InternalPort == 0:
			everyPort = true
		}
	}

	return port, everyPort
}

// hasInternet reports whether the namespace has a route to the internet, on any port.
func (p *Policy) hasInternet() bool {
	return slices.ContainsFunc(
		p.Routes,
		func(route api.Route) bool { return route.ToInternet != nil },
	)
}

// reachesInternet reports whether a route to the internet reaches `destination`: on its port, and
// with its address in no range the route blocks.
func (p *Policy) reachesInternet(destination netip.AddrPort) bool {
	p.parseOnce.Do(p.parse)

	return slices.ContainsFunc(p.internet, func(route internetRoute) bool {
		return (route.port == 0 || route.port == destination.Port()) &&
			!route.blocks(destination.Addr())
	})
}

// blocks reports whether the route blocks `address`.
func (r internetRoute) blocks(address netip.Addr) bool {
	return slices.ContainsFunc(r.blocked, func(p netip.Prefix) bool { return p.Contains(address) })
}

// parse parses the routes to the internet into internet and blockedDomains, the domains
// normalized as dnsfilter compares names. A range that doesn't parse was refused when the route
// was added, so it's left out.
func (p *Policy) parse() {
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

		for _, domain := range route.ToInternet.BlockedDomains {
			p.blockedDomains = append(p.blockedDomains, dnsfilter.Normalize(domain))
		}
	}
}

// ReadResolvers lists the nameservers in the resolv.conf at `path`, loopback ones included. It
// returns nil if the file can't be read, as a host without one has no resolvers to exempt.
func ReadResolvers(path string) []netip.Addr {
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

// BlockedDomains are the DNS names the routes to the internet block, which callers mustn't change.
// The routes are parsed once, so each DNS query doesn't build the list again.
func (p *Policy) BlockedDomains() []string {
	p.parseOnce.Do(p.parse)

	return p.blockedDomains
}
