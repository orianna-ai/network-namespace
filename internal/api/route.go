package api

import (
	"cmp"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"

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

// FromHost listens on a host port and carries each connection to a port inside.
type FromHost struct {
	// ExternalIP is the host address it listens on, DefaultFromHostExternalIP if empty. 0.0.0.0
	// or :: listens on every address, which the network can reach.
	ExternalIP string `json:"external_ip,omitempty"`

	// ExternalPort is the host port it listens on. If 0, it takes a free port, which get shows.
	ExternalPort uint16 `json:"external_port"`

	// InternalPort is the port inside that connections go to.
	InternalPort uint16 `json:"internal_port"`
}

// validate reports what's wrong with the route, if anything.
func (f FromHost) validate() error {
	if f.InternalPort == 0 {
		return errors.New("from-host needs --internal-port (internal_port)")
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

	// BlockedCIDRs are address ranges they may not reach, a bare IP being a range of one address:
	// exactly these, or DefaultBlockedCIDRs if a new route names none. An empty list blocks none.
	BlockedCIDRs []string `json:"blocked_cidrs"`

	// BlockedDomains are DNS names they may not resolve, each with every name under it: the
	// namespace answers queries for them with NXDOMAIN.
	BlockedDomains []string `json:"blocked_domains,omitempty"`
}

// validate reports what's wrong with the route, if anything.
func (t ToInternet) validate() error {
	for _, cidr := range t.BlockedCIDRs {
		if _, err := ParseCIDR(cidr); err != nil {
			return err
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

// withDefaultBlocks is `r`, a route to the internet that's new to a namespace, blocking
// DefaultBlockedCIDRs if it names no ranges. A route that names some, or an empty list, blocks
// exactly those.
func (r Route) withDefaultBlocks() Route {
	if r.ToInternet == nil || r.ToInternet.BlockedCIDRs != nil {
		return r
	}

	to := *r.ToInternet
	to.BlockedCIDRs = union(DefaultBlockedCIDRs, nil)
	r.ToInternet = &to

	return r
}

// AlsoBlockingDefaults is `r`, if it's a route to the internet that names ranges, blocking
// DefaultBlockedCIDRs as well, as route's --blocked-cidr flags add to them. JSON's blocked_cidrs
// is the whole list.
func (r Route) AlsoBlockingDefaults() Route {
	if r.ToInternet == nil || len(r.ToInternet.BlockedCIDRs) == 0 {
		return r
	}

	to := *r.ToInternet
	to.BlockedCIDRs = union(DefaultBlockedCIDRs, to.BlockedCIDRs)
	r.ToInternet = &to

	return r
}

// ParseCIDR parses `cidr`, an address range as 10.0.0.0/8, or a bare IP as a range of one address.
func ParseCIDR(cidr string) (netip.Prefix, error) {
	if ip, err := netip.ParseAddr(cidr); err == nil {
		return netip.PrefixFrom(ip.Unmap(), ip.Unmap().BitLen()), nil
	}

	prefix, err := netip.ParsePrefix(cidr)
	if err != nil {
		return netip.Prefix{}, fmt.Errorf("blocked_cidrs: %q isn't a CIDR or an IP", cidr)
	}

	return netip.PrefixFrom(prefix.Addr().Unmap(), prefix.Bits()).Masked(), nil
}

// ToHost lets commands inside reach the host's localhost: at the gateway address, and at 127.0.0.1
// on any port nothing inside listens on.
type ToHost struct {
	// InternalPort is the only port inside that reaches the host, or every port if 0.
	InternalPort uint16 `json:"internal_port,omitempty"`

	// ExternalPort is the host port InternalPort reaches, the same port if 0.
	ExternalPort uint16 `json:"external_port,omitempty"`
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
	// unix:///var/run/docker.sock or tcp://127.0.0.1:2375. If empty, route, create and replace use
	// their own DOCKER_HOST, or DefaultDockerHost without one.
	DockerHost string `json:"docker_host,omitempty"`

	// ExternalIP is the host loopback address containers publish their ports on. If empty, the
	// namespace picks a free one, which get's routes show.
	ExternalIP string `json:"external_ip,omitempty"`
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

	// key reports whether the field says which route it is. A route's other fields are settings.
	key bool

	// list reports whether the field holds a list of values.
	list bool
}

// fields are the route's fields, in the order String writes them.
func (r Route) fields() []field {
	switch {
	case r.FromHost != nil:
		return []field{
			key(stringField("external-ip", &r.FromHost.ExternalIP)),
			key(portField("external-port", &r.FromHost.ExternalPort)),
			key(portField("internal-port", &r.FromHost.InternalPort)),
		}
	case r.ToInternet != nil:
		return []field{
			key(portField("external-port", &r.ToInternet.ExternalPort)),
			cidrsField("blocked-cidr", &r.ToInternet.BlockedCIDRs),
			domainsField("blocked-domain", &r.ToInternet.BlockedDomains),
		}
	case r.ToHost != nil:
		return []field{
			key(portField("internal-port", &r.ToHost.InternalPort)),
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
		list: true,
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
		list: true,
	}
}

// key marks `f` as one of the fields that say which route it is.
func key(f field) field {
	f.key = true
	return f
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

// Key says which route `r` is: its kind and its key fields, as String writes them. A kind's key
// fields say which route it is, and its other fields are settings that adding the route again
// updates.
func (r Route) Key() string {
	if r.Kind() == "" {
		return r.String()
	}

	words := []string{commandKind(r.Kind())}

	for _, f := range r.fields() {
		if f.key {
			for _, value := range f.get() {
				words = append(words, "--"+f.name, value)
			}
		}
	}

	return strings.Join(words, " ")
}

// merged is `r`, updated with the settings of `other`, a route of the same key: a single value
// `other` gives replaces `r`'s, and lists join.
func (r Route) merged(other Route) Route {
	switch {
	case r.ToInternet != nil:
		to := *r.ToInternet
		to.BlockedCIDRs = union(to.BlockedCIDRs, other.ToInternet.BlockedCIDRs)
		to.BlockedDomains = union(to.BlockedDomains, other.ToInternet.BlockedDomains)
		r.ToInternet = &to
	case r.ToHost != nil:
		to := *r.ToHost
		to.ExternalPort = cmp.Or(other.ToHost.ExternalPort, to.ExternalPort)
		r.ToHost = &to
	case r.ToDocker != nil:
		to, given := *r.ToDocker, other.ToDocker
		to.InternalPort = cmp.Or(given.InternalPort, to.InternalPort)
		to.DockerHost = cmp.Or(given.DockerHost, to.DockerHost)
		to.ExternalIP = cmp.Or(given.ExternalIP, to.ExternalIP)
		r.ToDocker = &to
	}

	return r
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

// MatchesKey reports whether `r` is of `filter`'s kind and has each key field `filter` sets.
func (r Route) MatchesKey(filter Route) bool {
	if r.Kind() != filter.Kind() {
		return false
	}

	values := r.values()

	for _, f := range filter.fields() {
		for _, value := range f.get() {
			if f.key && !slices.Contains(values[f.name], value) {
				return false
			}
		}
	}

	return true
}

// CheckSettings reports a single-value setting `filter` gives that `r` doesn't have, and the value
// `r` has instead.
func (r Route) CheckSettings(filter Route) error {
	values := r.values()

	for _, f := range filter.fields() {
		for _, value := range f.get() {
			if !f.key && !f.list && !slices.Contains(values[f.name], value) {
				return fmt.Errorf("%s has --%s %s, not %s",
					r.Key(), f.name, cmp.Or(strings.Join(values[f.name], ","), "unset"), value)
			}
		}
	}

	return nil
}

// HasListValues reports whether `r` gives values of a list field.
func (r Route) HasListValues() bool {
	return slices.ContainsFunc(r.fields(), func(f field) bool { return f.list && len(f.get()) > 0 })
}

// WithoutValues is `r` without the values of its list fields that `filter` gives.
func (r Route) WithoutValues(filter Route) Route {
	if r.ToInternet != nil && filter.ToInternet != nil {
		to, given := *r.ToInternet, filter.ToInternet
		to.BlockedCIDRs = without(to.BlockedCIDRs, given.BlockedCIDRs)
		to.BlockedDomains = without(to.BlockedDomains, given.BlockedDomains)
		r.ToInternet = &to
	}

	return r
}

// without is `values` without those in `removed`.
func without(values, removed []string) []string {
	return slices.DeleteFunc(slices.Clone(values), func(v string) bool {
		return slices.Contains(removed, v)
	})
}

// values are the values of `r`'s fields, by name.
func (r Route) values() map[string][]string {
	values := map[string][]string{}
	for _, f := range r.fields() {
		values[f.name] = f.get()
	}

	return values
}
