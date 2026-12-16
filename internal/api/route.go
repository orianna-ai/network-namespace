package api

import (
	"cmp"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"slices"
	"strconv"
	"strings"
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

// DefaultExternalIP is the host address a from_host route listens on if it names none: only the
// host, and other namespaces through their gateways, reach it.
const DefaultExternalIP = "127.0.0.1"

// Localhost is 127.0.0.1, the address of the host's localhost and of the namespace's own.
var Localhost = netip.MustParseAddr(DefaultExternalIP)

// FromHost listens on a host port and carries each connection to a port inside.
type FromHost struct {
	// ExternalIP is the host address it listens on, DefaultExternalIP if empty. 0.0.0.0 or ::
	// listens on every address, which the network can reach.
	ExternalIP string `json:"external_ip,omitempty"`

	// ExternalPort is the host port it listens on. If 0, it takes a free port, which status shows.
	ExternalPort uint16 `json:"external_port"`

	// InternalPort is the port inside that connections go to.
	InternalPort uint16 `json:"internal_port"`
}

// validate reports what's wrong with the route, if anything.
func (f FromHost) validate() error {
	if f.InternalPort == 0 {
		return errors.New("a route from the host needs its port inside")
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

	// ExcludeCIDRs are address ranges they may not reach, such as a Kubernetes cluster's service
	// range, which is public. A bare IP is a range of one address.
	ExcludeCIDRs []string `json:"exclude_cidrs,omitempty"`
}

// validate reports what's wrong with the route, if anything.
func (t ToInternet) validate() error {
	for _, cidr := range t.ExcludeCIDRs {
		if _, err := ParseCIDR(cidr); err != nil {
			return err
		}
	}

	return nil
}

// Excludes reports whether the route keeps commands from reaching `address`.
func (t ToInternet) Excludes(address netip.Addr) bool {
	for _, cidr := range t.ExcludeCIDRs {
		if prefix, err := ParseCIDR(cidr); err == nil && prefix.Contains(address.Unmap()) {
			return true
		}
	}

	return false
}

// equal reports whether `t` and `other` are the same route to the internet.
func (t ToInternet) equal(other ToInternet) bool {
	return t.ExternalPort == other.ExternalPort && slices.Equal(t.ExcludeCIDRs, other.ExcludeCIDRs)
}

// ParseCIDR parses `cidr`, an address range as 10.0.0.0/8 or a bare IP, as a range of one address.
func ParseCIDR(cidr string) (netip.Prefix, error) {
	if ip, err := netip.ParseAddr(cidr); err == nil {
		return netip.PrefixFrom(ip.Unmap(), ip.Unmap().BitLen()), nil
	}

	prefix, err := netip.ParsePrefix(cidr)
	if err != nil {
		return netip.Prefix{}, fmt.Errorf("exclude_cidrs: %q isn't a CIDR or an IP", cidr)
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
		return errors.New("a route to a host port needs the port inside it maps to")
	}

	return nil
}

// ToDocker serves a Docker daemon's API inside, at DOCKER_HOST. Containers publish their ports on
// `external_ip` on the host, and those ports reach localhost inside.
type ToDocker struct {
	// InternalPort is where the API listens inside, 2375 if 0.
	InternalPort uint16 `json:"internal_port,omitempty"`

	// ExternalAddress is the Docker daemon on the host, 127.0.0.1:2375 if empty.
	ExternalAddress string `json:"external_address,omitempty"`

	// ExternalIP is where containers publish their ports on the host.
	ExternalIP string `json:"external_ip"`
}

// validate reports what's wrong with the route, if anything.
func (t ToDocker) validate() error {
	ip, err := netip.ParseAddr(t.ExternalIP)
	if err != nil || !ip.Is4() || !ip.IsLoopback() || ip == Localhost {
		return fmt.Errorf(
			"docker external_ip %q isn't a loopback address other than 127.0.0.1, "+
				"such as 127.0.0.2",
			t.ExternalIP,
		)
	}

	if t.ExternalAddress != "" && !validHostPort(t.ExternalAddress) {
		return fmt.Errorf(
			"docker external_address %q isn't HOST:PORT with a port from 1 to 65535, "+
				"such as 127.0.0.1:2375",
			t.ExternalAddress,
		)
	}

	return nil
}

// validHostPort reports whether `address` is a host and a port from 1 to 65535, as HOST:PORT or
// [IPv6]:PORT, with a host that's an IP address or a DNS name.
func validHostPort(address string) bool {
	host, port, err := net.SplitHostPort(address)
	if err != nil || host == "" {
		return false
	}

	if n, err := strconv.ParseUint(port, 10, 16); err != nil || n == 0 {
		return false
	}

	if _, err := netip.ParseAddr(host); err == nil {
		return true
	}

	return validDNSName(host)
}

// validDNSName reports whether `name` is a DNS name: dot-separated labels of 1 to 63 letters,
// digits, hyphens and underscores, neither starting nor ending with a hyphen, 253 bytes at most.
func validDNSName(name string) bool {
	if len(name) > 253 {
		return false
	}

	for label := range strings.SplitSeq(name, ".") {
		if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' ||
			strings.ContainsFunc(label, notInDNSName) {
			return false
		}
	}

	return true
}

// notInDNSName reports whether `c` can't be in a DNS name's label: it isn't an ASCII letter, a
// digit, a hyphen or an underscore, which Docker's and Compose's names may have.
func notInDNSName(c rune) bool {
	return (c < 'a' || c > 'z') && (c < 'A' || c > 'Z') && (c < '0' || c > '9') && c != '-' &&
		c != '_'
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

// String writes the route as route add takes it: its kind, then each field that isn't empty as a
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

// Equal reports whether `r` and `other` are the same route: of the same kind, with the same fields.
func (r Route) Equal(other Route) bool {
	return equalValues(r.FromHost, other.FromHost) &&
		equalBy(r.ToInternet, other.ToInternet, ToInternet.equal) &&
		equalValues(r.ToHost, other.ToHost) &&
		equalValues(r.ToDocker, other.ToDocker)
}

// equalValues reports whether `a` and `b` are both nil, or point to equal values.
func equalValues[T comparable](a, b *T) bool {
	return equalBy(a, b, func(a, b T) bool { return a == b })
}

// equalBy reports whether `a` and `b` are both nil, or point to values `equal` finds equal.
func equalBy[T any](a, b *T, equal func(T, T) bool) bool {
	return a == b || a != nil && b != nil && equal(*a, *b)
}

// Clashes reports whether `r` and `other` can't both be routes: two inbound routes listening on
// the same host port and address, or two routes to Docker. An inbound route with host port 0
// clashes with none.
func (r Route) Clashes(other Route) bool {
	if r.ToDocker != nil && other.ToDocker != nil {
		return true
	}

	if r.FromHost == nil || other.FromHost == nil || r.FromHost.ExternalPort == 0 ||
		r.FromHost.ExternalPort != other.FromHost.ExternalPort {
		return false
	}

	ipA, ipB := r.FromHost.hostIP(), other.FromHost.hostIP()

	return ipA == ipB || ipA.IsUnspecified() || ipB.IsUnspecified()
}

// hostIP is the host address the route listens on, with an IPv4-mapped IPv6 address as the IPv4
// address it is, or the zero address if ExternalIP isn't one.
func (f FromHost) hostIP() netip.Addr {
	ip, err := netip.ParseAddr(cmp.Or(f.ExternalIP, DefaultExternalIP))
	if err != nil {
		return netip.Addr{}
	}

	return ip.Unmap()
}

// ParseRoute parses a route as String writes it and route add takes it: its kind, as from-host,
// to-internet, to-host or to-docker, then its fields as flags, each --name VALUE or --name=VALUE.
// A field left out is empty.
func ParseRoute(args []string) (Route, error) {
	if len(args) == 0 {
		return Route{}, fmt.Errorf("a route needs its kind: %s", strings.Join(commandKinds(), ", "))
	}

	route, err := newRoute(args[0])
	if err != nil {
		return Route{}, err
	}

	values, err := parseFlags(args[1:])
	if err != nil {
		return Route{}, err
	}

	for _, value := range values {
		if err := route.set(value[0], value[1]); err != nil {
			return Route{}, err
		}
	}

	return route, nil
}

// Matches reports whether the route is of `filter`'s kind and has each field `filter` sets.
func (r Route) Matches(filter Route) bool {
	if r.Kind() != filter.Kind() {
		return false
	}

	values := map[string][]string{}
	for _, f := range r.fields() {
		values[f.name] = f.get()
	}

	for _, f := range filter.fields() {
		for _, value := range f.get() {
			if !slices.Contains(values[f.name], value) {
				return false
			}
		}
	}

	return true
}

// field is one of a route's fields, by its flag's name.
type field struct {
	// name is the field's flag, without its dashes: its JSON name, with - for _.
	name string

	// get writes the field's values: none if it's empty, and one unless it's a list.
	get func() []string

	// set parses `value` into the field.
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
			cidrsField("exclude-cidr", &r.ToInternet.ExcludeCIDRs),
		}
	case r.ToHost != nil:
		return []field{
			portField("internal-port", &r.ToHost.InternalPort),
			portField("external-port", &r.ToHost.ExternalPort),
		}
	case r.ToDocker != nil:
		return []field{
			stringField("external-ip", &r.ToDocker.ExternalIP),
			stringField("external-address", &r.ToDocker.ExternalAddress),
			portField("internal-port", &r.ToDocker.InternalPort),
		}
	default:
		return nil
	}
}

// set parses `value` into the field `name`.
func (r Route) set(name, value string) error {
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

			*p = append(*p, prefix.String())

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

// newRoute is an empty route of the kind `kind`, as route add names it.
func newRoute(kind string) (Route, error) {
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

// commandKind is the kind `kind` as route add names it: from-host for from_host.
func commandKind(kind string) string {
	return strings.ReplaceAll(kind, "_", "-")
}

// commandKinds are the kinds of route, as route add names them.
func commandKinds() []string {
	kinds := []string{KindFromHost, KindToInternet, KindToHost, KindToDocker}
	for i, kind := range kinds {
		kinds[i] = commandKind(kind)
	}

	return kinds
}

// parseFlags parses `args` as flags, each --name VALUE or --name=VALUE, into names and values.
func parseFlags(args []string) ([][2]string, error) {
	var values [][2]string

	for i := 0; i < len(args); i++ {
		name, ok := strings.CutPrefix(args[i], "--")
		if !ok || name == "" {
			return nil, fmt.Errorf("%q isn't a flag: give each field as --name VALUE", args[i])
		}

		if name, value, ok := strings.Cut(name, "="); ok {
			values = append(values, [2]string{name, value})
			continue
		}

		if i+1 == len(args) {
			return nil, fmt.Errorf("--%s needs a value", name)
		}

		values = append(values, [2]string{name, args[i+1]})
		i++
	}

	return values, nil
}
