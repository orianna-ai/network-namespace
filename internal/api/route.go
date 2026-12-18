package api

import (
	"cmp"
	"errors"
	"fmt"
	"maps"
	"net"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"go4.org/netipx"

	"github.com/orianna-ai/network-namespace/internal/dnsfilter"
)

// Route is one way connections go into or out of the namespace. Exactly one field is set, and each
// kind has its own type with only the options that mean something for it.
type Route struct {
	// FromHost carries connections from a host port to a port inside.
	FromHost *FromHost `json:"from_host,omitempty"`

	// ToInternet lets commands inside reach public addresses.
	ToInternet *ToInternet `json:"to_internet,omitempty"`

	// ToHost lets commands inside reach the host's localhost.
	ToHost *ToHost `json:"to_host,omitempty"`

	// ToDocker serves the host's Docker API inside.
	ToDocker *ToDocker `json:"to_docker,omitempty"`
}

// DefaultFromHostExternalIP is the host address a from_host route listens on if it names none:
// only the host, and other namespaces through their gateways, reach it.
const DefaultFromHostExternalIP = "127.0.0.1"

// Localhost is 127.0.0.1, the address of the host's localhost and of the namespace's own.
var Localhost = netip.MustParseAddr("127.0.0.1")

// FromHost listens on a host port and carries each connection to a port inside, or, with no
// InternalPort, forwards every TCP port listening inside, each from a host port of its own.
type FromHost struct {
	// ExternalIP is the host address it listens on, DefaultFromHostExternalIP if empty. 0.0.0.0
	// or :: listens on every address, which the network can reach.
	ExternalIP string `json:"external_ip,omitempty"`

	// ExternalPort is the host port it listens on. If 0, it takes a free port. A route for every
	// port has none, and takes a free port for each port it forwards.
	ExternalPort uint16 `json:"external_port,omitempty"`

	// InternalPort is the port inside that connections go to, or every port if 0: then each port
	// listening inside, as status.listening_ports lists them, is forwarded from a free host port,
	// but for the ports a route for a port carries, which comes before a route for every port.
	InternalPort uint16 `json:"internal_port,omitempty"`
}

// EveryPort reports whether the route forwards every port listening inside, as it has no
// InternalPort.
func (f FromHost) EveryPort() bool {
	return f.InternalPort == 0
}

// validate reports what's wrong with the route, if anything.
func (f FromHost) validate() error {
	if f.EveryPort() && f.ExternalPort != 0 {
		return errors.New(
			"from-host's --external-port needs --internal-port (internal_port): " +
				"a route for every port takes a free host port for each",
		)
	}

	if f.ExternalIP != "" {
		if _, err := netip.ParseAddr(f.ExternalIP); err != nil {
			return fmt.Errorf(
				"external_ip %q isn't an IP address, such as 127.0.0.1 or 0.0.0.0",
				f.ExternalIP,
			)
		}
	}

	return nil
}

// ToInternet lets commands inside reach public addresses, and the host's DNS resolvers.
type ToInternet struct {
	// ExternalPort is the only port they may reach, or every port if 0.
	ExternalPort uint16 `json:"external_port,omitempty"`

	// BlockedCIDRs are address ranges they may not reach, on top of DefaultBlockedCIDRs. A bare
	// IP is a range of one address. In a running route, it's every range blocked.
	BlockedCIDRs []string `json:"blocked_cidrs,omitempty"`

	// AllowedCIDRs are address ranges they may reach even inside a blocked range, such as a
	// cluster's services on 10.0.0.0/8.
	AllowedCIDRs []string `json:"allowed_cidrs,omitempty"`

	// BlockedDomains are DNS names they may not resolve, each with every name under it: the
	// namespace answers queries for them with NXDOMAIN.
	BlockedDomains []string `json:"blocked_domains,omitempty"`
}

// validate reports what's wrong with the route, if anything.
func (t ToInternet) validate() error {
	for _, cidr := range t.BlockedCIDRs {
		if _, err := ParseCIDR(cidr); err != nil {
			return fmt.Errorf("blocked_cidrs: %w", err)
		}
	}

	for _, cidr := range t.AllowedCIDRs {
		if _, err := ParseCIDR(cidr); err != nil {
			return fmt.Errorf("allowed_cidrs: %w", err)
		}
	}

	for _, domain := range t.BlockedDomains {
		if !validDomain(dnsfilter.Normalize(domain)) {
			return fmt.Errorf("blocked_domains: %q isn't a DNS name", domain)
		}
	}

	return nil
}

// validDomain reports whether `name` is a DNS name: dot-separated labels of 1 to 63 letters,
// digits, hyphens and underscores, 253 bytes at most.
func validDomain(name string) bool {
	if name == "" || len(name) > 253 {
		return false
	}

	for label := range strings.SplitSeq(name, ".") {
		if label == "" || len(label) > 63 || strings.ContainsFunc(label, notInLabel) {
			return false
		}
	}

	return true
}

// notInLabel reports whether `c` can't be in a DNS label as validDomain takes one.
func notInLabel(c rune) bool {
	return (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '-' && c != '_'
}

// DefaultBlockedCIDRs are the ranges a new route to the internet blocks: addresses that aren't on
// the internet, so that only a route to the host reaches the host and its networks.
var DefaultBlockedCIDRs = []string{
	"0.0.0.0/8",       // "this network"
	"10.0.0.0/8",      // private (RFC 1918), such as a Kubernetes pod network
	"100.64.0.0/10",   // carrier-grade NAT
	"127.0.0.0/8",     // loopback
	"169.254.0.0/16",  // link-local, including the cloud's metadata server
	"172.16.0.0/12",   // private (RFC 1918)
	"192.0.0.0/24",    // IETF protocol assignments
	"192.0.2.0/24",    // documentation (TEST-NET-1)
	"192.168.0.0/16",  // private (RFC 1918)
	"198.18.0.0/15",   // benchmarking
	"198.51.100.0/24", // documentation (TEST-NET-2)
	"203.0.113.0/24",  // documentation (TEST-NET-3)
	"224.0.0.0/4",     // multicast
	"240.0.0.0/4",     // reserved, and broadcast
	"::/128",          // unspecified
	"::1/128",         // loopback
	"100::/64",        // discard
	"2001:db8::/32",   // documentation
	"fc00::/7",        // unique local
	"fe80::/10",       // link-local
	"ff00::/8",        // multicast
}

// Realized is the route as it runs. Its BlockedCIDRs are every range it blocks, sorted:
// DefaultBlockedCIDRs and BlockedCIDRs, with AllowedCIDRs cut out of them.
func (t ToInternet) Realized() ToInternet {
	allowed := make([]netip.Prefix, 0, len(t.AllowedCIDRs))
	for _, cidr := range t.AllowedCIDRs {
		if prefix, err := ParseCIDR(cidr); err == nil {
			allowed = append(allowed, prefix)
		}
	}

	var blocked []string

	for _, cidr := range union(DefaultBlockedCIDRs, t.BlockedCIDRs) {
		for _, prefix := range without(cidr, allowed) {
			blocked = append(blocked, prefix.String())
		}
	}

	t.BlockedCIDRs = union(blocked, nil)
	t.AllowedCIDRs = union(t.AllowedCIDRs, nil)

	return t
}

// without is the range `cidr`, which parses, as the fewest ranges that leave out those in
// `allowed`.
func without(cidr string, allowed []netip.Prefix) []netip.Prefix {
	var builder netipx.IPSetBuilder

	prefix, _ := ParseCIDR(cidr)
	builder.AddPrefix(prefix)

	for _, a := range allowed {
		builder.RemovePrefix(a)
	}

	set, _ := builder.IPSet()

	return set.Prefixes()
}

// ParseCIDR parses `cidr`, an address range as 10.0.0.0/8, or a bare IP as a range of one address.
// An IPv4-mapped IPv6 range is the IPv4 range it maps.
func ParseCIDR(cidr string) (netip.Prefix, error) {
	if ip, err := netip.ParseAddr(cidr); err == nil {
		return netip.PrefixFrom(ip.Unmap(), ip.Unmap().BitLen()), nil
	}

	prefix, err := netip.ParsePrefix(cidr)
	if err != nil {
		return netip.Prefix{}, fmt.Errorf("%q isn't a CIDR or an IP", cidr)
	}

	if prefix.Addr().Is4In6() {
		return unmapPrefix(prefix)
	}

	return prefix.Masked(), nil
}

// unmapPrefix is `prefix`, an IPv4-mapped IPv6 range, as the IPv4 range it maps. It's an error if
// `prefix` is wider than ::ffff:0:0/96, as it then holds addresses that map none.
func unmapPrefix(prefix netip.Prefix) (netip.Prefix, error) {
	const mappedBits = 96

	if prefix.Bits() < mappedBits {
		return netip.Prefix{}, fmt.Errorf(
			"%s is wider than the IPv4-mapped range ::ffff:0:0/96", prefix)
	}

	return netip.PrefixFrom(prefix.Addr().Unmap(), prefix.Bits()-mappedBits).Masked(), nil
}

// ToHost lets commands inside reach the host's localhost: at the gateway address, and at 127.0.0.1
// on any port nothing inside listens on.
type ToHost struct {
	// InternalPort is the only port inside that reaches the host, or every port if 0.
	InternalPort uint16 `json:"internal_port,omitempty"`

	// ExternalPort is the host port InternalPort reaches, the same port if 0.
	ExternalPort uint16 `json:"external_port,omitempty"`
}

// Realized is the route as it runs, with ExternalPort set to InternalPort if it's 0.
func (t ToHost) Realized() ToHost {
	t.ExternalPort = cmp.Or(t.ExternalPort, t.InternalPort)

	return t
}

// ToHostPort is the host port the to_host routes among `routes` carry `port` inside to, if one
// does. The first route for `port` comes before the others, and before a route for every port,
// which carries `port` to the same host port.
func ToHostPort(routes []Route, port uint16) (uint16, bool) {
	everyPort := false

	for _, route := range routes {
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

// validate reports what's wrong with the route, if anything.
func (t ToHost) validate() error {
	if t.InternalPort == 0 && t.ExternalPort != 0 {
		return errors.New("to-host's --external-port needs --internal-port (internal_port)")
	}

	return nil
}

const (
	// DefaultDockerHost is the Docker daemon a route to Docker reaches if neither it nor
	// DOCKER_HOST gives one.
	DefaultDockerHost = "unix:///var/run/docker.sock"

	// DefaultDockerInternalPort is where a route to Docker serves the API inside if it gives none.
	DefaultDockerInternalPort = 2375

	// dockerTCPPort is the port a DOCKER_HOST of tcp://HOST dials, as Docker has it.
	dockerTCPPort = "2375"
)

// ToDocker serves a Docker daemon's API inside, at DOCKER_HOST. Containers publish their ports on
// `external_ip` on the host, and those ports reach localhost inside.
type ToDocker struct {
	// InternalPort is where the API listens inside, 2375 if 0.
	InternalPort uint16 `json:"internal_port,omitempty"`

	// DockerHost is the Docker daemon requests pass through to, written as DOCKER_HOST is:
	// unix:///var/run/docker.sock or tcp://127.0.0.1:2375. If empty, route uses
	// its own DOCKER_HOST, or DefaultDockerHost without one.
	DockerHost string `json:"docker_host,omitempty"`

	// ExternalIP is the host loopback address containers publish their ports on. If empty, the
	// namespace picks a free one, which status.routes shows.
	ExternalIP string `json:"external_ip,omitempty"`
}

// WithDefaults is the route with DefaultDockerHost and DefaultDockerInternalPort filled in if it
// gives none.
func (t ToDocker) WithDefaults() ToDocker {
	t.DockerHost = cmp.Or(t.DockerHost, DefaultDockerHost)
	t.InternalPort = cmp.Or(t.InternalPort, DefaultDockerInternalPort)

	return t
}

// validate reports what's wrong with the route, if anything.
func (t ToDocker) validate() error {
	if t.ExternalIP != "" {
		ip, err := netip.ParseAddr(t.ExternalIP)
		if err != nil || !ip.Is4() || !ip.IsLoopback() || ip == Localhost {
			return fmt.Errorf(
				"docker external_ip %q isn't a loopback address other than 127.0.0.1, "+
					"such as 127.0.0.2",
				t.ExternalIP,
			)
		}
	}

	if t.DockerHost != "" {
		if _, _, err := ParseDockerHost(t.DockerHost); err != nil {
			return err
		}
	}

	return nil
}

// ParseDockerHost reads `dockerHost`, a Docker daemon as DOCKER_HOST names one, as the network and
// address to dial it at: unix:///PATH or tcp://HOST:PORT, on port 2375 if it gives none.
func ParseDockerHost(dockerHost string) (string, string, error) {
	invalid := fmt.Errorf(
		"docker_host %q isn't unix:///PATH or tcp://HOST:PORT, "+
			"such as unix:///var/run/docker.sock or tcp://127.0.0.1:2375",
		dockerHost,
	)

	u, err := url.Parse(dockerHost)
	if err != nil {
		return "", "", invalid
	}

	switch {
	case u.Scheme == "unix" && u.Host == "" && u.Path != "":
		return "unix", u.Path, nil
	case u.Scheme == "tcp" && u.Hostname() != "" && (u.Path == "" || u.Path == "/"):
		port, err := strconv.ParseUint(cmp.Or(u.Port(), dockerTCPPort), 10, 16)
		if err != nil || port == 0 {
			return "", "", invalid
		}

		return "tcp", net.JoinHostPort(u.Hostname(), strconv.Itoa(int(port))), nil
	default:
		return "", "", invalid
	}
}

// The kinds of route, by their field's name.
const (
	// KindFromHost is a route from a host port to a port inside.
	KindFromHost = "from_host"

	// KindToInternet is a route to public addresses.
	KindToInternet = "to_internet"

	// KindToHost is a route to the host's localhost.
	KindToHost = "to_host"

	// KindToDocker is a route to the host's Docker daemon.
	KindToDocker = "to_docker"
)

// Kind is the name of the route's kind, or "" if it has none or several.
func (r Route) Kind() string {
	kind, set := "", 0

	if r.FromHost != nil {
		kind, set = KindFromHost, set+1
	}

	if r.ToInternet != nil {
		kind, set = KindToInternet, set+1
	}

	if r.ToHost != nil {
		kind, set = KindToHost, set+1
	}

	if r.ToDocker != nil {
		kind, set = KindToDocker, set+1
	}

	if set != 1 {
		return ""
	}

	return kind
}

// String writes the route as route takes it: its kind, then each field that isn't empty as a
// flag, as in "from-host --external-port 8080 --internal-port 3000". A route of no kind or of
// several is written as such.
func (r Route) String() string {
	if r == (Route{}) {
		return "an empty route"
	}

	if r.Kind() == "" {
		return "a route of several kinds"
	}

	words := []string{commandKind(r.Kind())}
	for _, f := range r.fields() {
		for _, value := range f.get() {
			words = append(words, "--"+f.name, value)
		}
	}

	return strings.Join(words, " ")
}

// validate reports what's wrong with the route, if anything: that it isn't of exactly one kind,
// or what's wrong with its kind's fields.
func (r Route) validate() error {
	switch {
	case r.Kind() == "":
		return fmt.Errorf(
			"set exactly one of %s, %s, %s and %s",
			KindFromHost,
			KindToInternet,
			KindToHost,
			KindToDocker,
		)

	case r.FromHost != nil:
		return r.FromHost.validate()

	case r.ToInternet != nil:
		return r.ToInternet.validate()

	case r.ToHost != nil:
		return r.ToHost.validate()

	case r.ToDocker != nil:
		return r.ToDocker.validate()

	default:
		return nil
	}
}

// DefaultName is the name a route added without one gets: its kind, and the port it's for if it
// has one. That's from-host-3000 for the port inside, or from-host for every port, to-host-5432
// for the port inside, or to-host for every port, to-internet-443 for the port outside, or
// to-internet for every port, and to-docker, as a namespace has one.
func (r Route) DefaultName() string {
	var port uint16

	switch {
	case r.FromHost != nil:
		port = r.FromHost.InternalPort
	case r.ToHost != nil:
		port = r.ToHost.InternalPort
	case r.ToInternet != nil:
		port = r.ToInternet.ExternalPort
	}

	if port == 0 {
		return commandKind(r.Kind())
	}

	return fmt.Sprintf("%s-%d", commandKind(r.Kind()), port)
}

// CheckClash refuses `route` as `name` if it would clash with one of `routes` of another name,
// and names that route, the first by name if several would.
func CheckClash(routes map[string]Route, name string, route Route) error {
	for _, other := range slices.Sorted(maps.Keys(routes)) {
		if other != name && routes[other].Clashes(route) {
			port := route.FromHost.ExternalPort
			return fmt.Errorf("host port %d is taken by route %s", port, other)
		}
	}

	return nil
}

// Clashes reports whether `r` and `other` are two from_host routes listening on the same host port
// and address, which can't both be routes. One with host port 0 clashes with none.
func (r Route) Clashes(other Route) bool {
	if r.FromHost == nil || other.FromHost == nil || r.FromHost.ExternalPort == 0 ||
		r.FromHost.ExternalPort != other.FromHost.ExternalPort {
		return false
	}

	ipA, ipB := r.FromHost.HostAddress().Addr(), other.FromHost.HostAddress().Addr()

	return ipA == ipB || ipA.IsUnspecified() || ipB.IsUnspecified()
}

// HostAddress is the host address and port the route listens on, with an IPv4-mapped IPv6 address
// as the IPv4 address it is. Its address is the zero address if ExternalIP isn't one.
func (f FromHost) HostAddress() netip.AddrPort {
	ip, err := netip.ParseAddr(cmp.Or(f.ExternalIP, DefaultFromHostExternalIP))
	if err != nil {
		return netip.AddrPort{}
	}

	return netip.AddrPortFrom(ip.Unmap(), f.ExternalPort)
}

// field is one of a route's fields, by its flag's name.
type field struct {
	// name is the field's flag, without its dashes: its JSON name, with - for _, in the
	// singular for a list.
	name string

	// get writes the field's values: none if it's empty, and one unless it's a list.
	get func() []string

	// set parses `value` into the field, or adds it to a list.
	set func(value string) error
}

// fields are the route's fields, in the order String writes them.
func (r Route) fields() []field {
	switch {
	case r.FromHost != nil:
		return []field{
			stringField("external-ip", &r.FromHost.ExternalIP),
			portField("external-port", &r.FromHost.ExternalPort),
			portField("internal-port", &r.FromHost.InternalPort),
		}
	case r.ToInternet != nil:
		return []field{
			portField("external-port", &r.ToInternet.ExternalPort),
			cidrsField("blocked-cidr", &r.ToInternet.BlockedCIDRs),
			cidrsField("allowed-cidr", &r.ToInternet.AllowedCIDRs),
			domainsField("blocked-domain", &r.ToInternet.BlockedDomains),
		}
	case r.ToHost != nil:
		return []field{
			portField("internal-port", &r.ToHost.InternalPort),
			portField("external-port", &r.ToHost.ExternalPort),
		}
	case r.ToDocker != nil:
		return []field{
			stringField("docker-host", &r.ToDocker.DockerHost),
			stringField("external-ip", &r.ToDocker.ExternalIP),
			portField("internal-port", &r.ToDocker.InternalPort),
		}
	default:
		return nil
	}
}

// Set parses `value` into the field `name`, as route's flag --name gives it, or adds it to a list.
func (r Route) Set(name, value string) error {
	for _, f := range r.fields() {
		if f.name == name {
			return f.set(value)
		}
	}

	return fmt.Errorf("%s has no --%s", commandKind(r.Kind()), name)
}

// stringField is the field `name`, held in `p`.
func stringField(name string, p *string) field {
	return field{
		name: name,
		get:  func() []string { return nonEmpty(*p) },
		set:  func(value string) error { *p = value; return nil },
	}
}

// cidrsField is the list field `name`, held in `p`, of address ranges. Each flag adds one.
func cidrsField(name string, p *[]string) field {
	return field{
		name: name,
		get:  func() []string { return *p },
		set: func(value string) error {
			prefix, err := ParseCIDR(value)
			if err != nil {
				return fmt.Errorf("--%s %q isn't a CIDR or an IP", name, value)
			}

			*p = union(*p, []string{prefix.String()})

			return nil
		},
	}
}

// domainsField is the list field `name`, held in `p`, of DNS names. Each flag adds one.
func domainsField(name string, p *[]string) field {
	return field{
		name: name,
		get:  func() []string { return *p },
		set: func(value string) error {
			domain := dnsfilter.Normalize(value)
			if !validDomain(domain) {
				return fmt.Errorf("--%s %q isn't a DNS name", name, value)
			}

			*p = union(*p, []string{domain})

			return nil
		},
	}
}

// nonEmpty is `value` alone, or nothing if it's empty.
func nonEmpty(value string) []string {
	if value == "" {
		return nil
	}

	return []string{value}
}

// portField is the port field `name`, held in `p`. A port of 0 is empty, so a flag can't set it: a
// filter of 0 would match every port.
func portField(name string, p *uint16) field {
	return field{
		name: name,
		get: func() []string {
			if *p == 0 {
				return nil
			}

			return []string{strconv.Itoa(int(*p))}
		},
		set: func(value string) error {
			port, err := strconv.ParseUint(value, 10, 16)
			if err != nil {
				return fmt.Errorf("--%s %q isn't a port", name, value)
			}

			if port == 0 {
				return fmt.Errorf("--%s 0 isn't a port: leave the flag out instead", name)
			}

			*p = uint16(port)

			return nil
		},
	}
}

// NewRoute is an empty route of the kind `kind`, as route names it: from-host, to-internet,
// to-host or to-docker. [Route.Set] sets its fields.
func NewRoute(kind string) (Route, error) {
	switch kind {
	case commandKind(KindFromHost):
		return Route{FromHost: &FromHost{}}, nil
	case commandKind(KindToInternet):
		return Route{ToInternet: &ToInternet{}}, nil
	case commandKind(KindToHost):
		return Route{ToHost: &ToHost{}}, nil
	case commandKind(KindToDocker):
		return Route{ToDocker: &ToDocker{}}, nil
	default:
		return Route{}, fmt.Errorf(
			"%q isn't a kind of route: use %s",
			kind,
			strings.Join(commandKinds(), ", "),
		)
	}
}

// commandKind is the kind `kind` as route names it: from-host for from_host.
func commandKind(kind string) string {
	return strings.ReplaceAll(kind, "_", "-")
}

// commandKinds are the kinds of route, as route names them.
func commandKinds() []string {
	kinds := []string{KindFromHost, KindToInternet, KindToHost, KindToDocker}
	for i, kind := range kinds {
		kinds[i] = commandKind(kind)
	}

	return kinds
}

// union is the values in `a` or `b`, sorted, each once.
func union(a, b []string) []string {
	if len(a)+len(b) == 0 {
		return nil
	}

	values := slices.Concat(a, b)
	slices.Sort(values)

	return slices.Compact(values)
}
