//go:build linux

package netns

import (
	"encoding/binary"
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"time"

	"github.com/google/nftables"
	"github.com/google/nftables/expr"
	"github.com/vishvananda/netlink"
	"github.com/vishvananda/netlink/nl"
	"golang.org/x/sys/unix"

	"github.com/orianna-ai/network-namespace/internal/api"
	"github.com/orianna-ai/network-namespace/internal/sockdiag"
)

// fallbackInterval is how often the helper looks for ports the command started or stopped
// listening on. The set it keeps is only a fast path: a connection to a port the command just
// started listening on goes to the daemon, which finds the listener and carries it back in.
const fallbackInterval = 250 * time.Millisecond

// routeLocalnet is IPV4_DEVCONF_ROUTE_LOCALNET, the index of route_localnet in a device's IPv4
// settings.
const routeLocalnet = 26

// insideMark marks the helper's own connections inside, which the NAT rule leaves alone.
const insideMark = 0x6e6e

// fallback sends TCP connections to 127.0.0.1 inside the namespace to an address on the gateway's
// side, unless something inside listens on the port. It keeps an nftables set of the ports
// listening inside, which the NAT rule leaves alone.
type fallback struct {
	// conn is the nftables connection the fallback changes its table through.
	conn *nftables.Conn

	// tap names the TAP device the fallback's connections leave through.
	tap string

	// table holds the fallback's NAT rules and set.
	table *nftables.Table

	// set holds the ports listening inside, which the NAT rule leaves alone.
	set *nftables.Set

	// inside are the ports in the set.
	inside map[uint16]bool

	// keepLocalnet keeps the namespace routing loopback addresses after stop, for the DNS rules.
	keepLocalnet bool

	// done is closed to stop keeping the set.
	done chan struct{}

	// stopped is closed once the set is no longer kept.
	stopped chan struct{}
}

// startFallback installs the fallback `config` describes and keeps its set in step until stop.
func startFallback(config helperConfig) (*fallback, error) {
	f, err := setupFallback(config.TapName, config.Fallback)
	if err != nil {
		return nil, err
	}

	f.keepLocalnet = len(config.Resolvers) > 0

	if err := f.sync(); err != nil {
		_ = f.remove()
		return nil, err
	}

	go f.run()

	return f, nil
}

// stop stops keeping the set, and removes the NAT rules.
func (f *fallback) stop() error {
	close(f.done)
	<-f.stopped

	return f.remove()
}

// remove removes the NAT rules, and stops routing loopback addresses unless DNS needs them.
func (f *fallback) remove() error {
	f.conn.DelTable(f.table)

	err := f.conn.Flush()
	if f.keepLocalnet {
		return err
	}

	return errors.Join(err, setRouteLocalnet(f.tap, false))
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

// setupDNS sends DNS queries over TCP and UDP to `resolvers`, the host's resolvers on loopback
// addresses, out through `tapName` to `target`. Inside, those addresses are the namespace's own,
// where nothing answers. Its chain runs just ahead of the fallback's, which would send queries to
// 127.0.0.1 to the host's localhost.
func setupDNS(tapName string, resolvers []netip.Addr, target netip.Addr) error {
	if len(resolvers) == 0 {
		return nil
	}

	if err := setRouteLocalnet(tapName, true); err != nil {
		return err
	}

	conn, err := nftables.New()
	if err != nil {
		return err
	}

	table := conn.AddTable(
		&nftables.Table{Family: nftables.TableFamilyIPv4, Name: "network-namespace-dns"},
	)

	output := conn.AddChain(&nftables.Chain{
		Name:     "output",
		Table:    table,
		Type:     nftables.ChainTypeNAT,
		Hooknum:  nftables.ChainHookOutput,
		Priority: nftables.ChainPriorityRef(*nftables.ChainPriorityNATDest - 1),
	})

	for _, resolver := range resolvers {
		for _, protocol := range []byte{unix.IPPROTO_TCP, unix.IPPROTO_UDP} {
			conn.AddRule(dnsRule(table, output, resolver, protocol, target))
		}
	}

	addMasquerade(conn, table, tapName)

	if err := conn.Flush(); err != nil {
		return fmt.Errorf("install the DNS rules: %w", err)
	}

	return nil
}

// setupFallback lets connections to 127.0.0.1 leave through `tapName` and installs the NAT rules
// that send them to `target`.
func setupFallback(tapName string, target netip.Addr) (*fallback, error) {
	if err := setRouteLocalnet(tapName, true); err != nil {
		return nil, err
	}

	conn, err := nftables.New()
	if err != nil {
		return nil, err
	}

	table := conn.AddTable(
		&nftables.Table{Family: nftables.TableFamilyIPv4, Name: "network-namespace"},
	)

	set := &nftables.Set{Table: table, Name: "inside", KeyType: nftables.TypeInetService}
	if err := conn.AddSet(set, nil); err != nil {
		return nil, err
	}

	output := conn.AddChain(&nftables.Chain{
		Name:     "output",
		Table:    table,
		Type:     nftables.ChainTypeNAT,
		Hooknum:  nftables.ChainHookOutput,
		Priority: nftables.ChainPriorityNATDest,
	})

	conn.AddRule(fallbackRule(table, output, set, target))

	addMasquerade(conn, table, tapName)

	if err := conn.Flush(); err != nil {
		return nil, fmt.Errorf("install the NAT rules: %w", err)
	}

	return &fallback{
		tap:     tapName,
		conn:    conn,
		table:   table,
		set:     set,
		inside:  map[uint16]bool{},
		done:    make(chan struct{}),
		stopped: make(chan struct{}),
	}, nil
}

// addMasquerade gives packets from loopback addresses that leave through `tapName` the namespace's
// address, so that their replies come back to it.
func addMasquerade(conn *nftables.Conn, table *nftables.Table, tapName string) {
	postrouting := conn.AddChain(&nftables.Chain{
		Name:     "postrouting",
		Table:    table,
		Type:     nftables.ChainTypeNAT,
		Hooknum:  nftables.ChainHookPostrouting,
		Priority: nftables.ChainPriorityNATSource,
	})

	conn.AddRule(masqueradeRule(table, postrouting, tapName))
}

// dnsRule sends DNS queries over `protocol` to `resolver` to `target`:
//
//	ip daddr resolver meta l4proto protocol th dport 53 dnat to target
func dnsRule(
	table *nftables.Table,
	chain *nftables.Chain,
	resolver netip.Addr,
	protocol byte,
	target netip.Addr,
) *nftables.Rule {
	return &nftables.Rule{Table: table, Chain: chain, Exprs: []expr.Any{
		&expr.Payload{DestRegister: 1, Base: expr.PayloadBaseNetworkHeader, Offset: 16, Len: 4},
		&expr.Cmp{Op: expr.CmpOpEq, Register: 1, Data: resolver.AsSlice()},
		&expr.Meta{Key: expr.MetaKeyL4PROTO, Register: 1},
		&expr.Cmp{Op: expr.CmpOpEq, Register: 1, Data: []byte{protocol}},
		&expr.Payload{DestRegister: 1, Base: expr.PayloadBaseTransportHeader, Offset: 2, Len: 2},
		&expr.Cmp{Op: expr.CmpOpEq, Register: 1, Data: binary.BigEndian.AppendUint16(nil, 53)},
		&expr.Immediate{Register: 1, Data: target.AsSlice()},
		&expr.NAT{Type: expr.NATTypeDestNAT, Family: unix.NFPROTO_IPV4, RegAddrMin: 1},
	}}
}

// fallbackRule sends TCP connections to 127.0.0.1 whose port isn't in `set` to `target`, unless
// they carry insideMark:
//
//	meta mark != insideMark ip daddr 127.0.0.1 tcp dport != @inside dnat to target
func fallbackRule(
	table *nftables.Table,
	chain *nftables.Chain,
	set *nftables.Set,
	target netip.Addr,
) *nftables.Rule {
	return &nftables.Rule{Table: table, Chain: chain, Exprs: []expr.Any{
		&expr.Meta{Key: expr.MetaKeyMARK, Register: 1},
		&expr.Cmp{
			Op:       expr.CmpOpNeq,
			Register: 1,
			Data:     binary.NativeEndian.AppendUint32(nil, insideMark),
		},
		&expr.Payload{DestRegister: 1, Base: expr.PayloadBaseNetworkHeader, Offset: 16, Len: 4},
		&expr.Cmp{Op: expr.CmpOpEq, Register: 1, Data: []byte{127, 0, 0, 1}},
		&expr.Meta{Key: expr.MetaKeyL4PROTO, Register: 1},
		&expr.Cmp{Op: expr.CmpOpEq, Register: 1, Data: []byte{unix.IPPROTO_TCP}},
		&expr.Payload{DestRegister: 1, Base: expr.PayloadBaseTransportHeader, Offset: 2, Len: 2},
		&expr.Lookup{SourceRegister: 1, SetName: set.Name, SetID: set.ID, Invert: true},
		&expr.Immediate{Register: 1, Data: target.AsSlice()},
		&expr.NAT{Type: expr.NATTypeDestNAT, Family: unix.NFPROTO_IPV4, RegAddrMin: 1},
	}}
}

// masqueradeRule gives packets from loopback addresses that leave through `tapName` the
// namespace's address:
//
//	oifname tapName ip saddr 127.0.0.0/8 masquerade
func masqueradeRule(table *nftables.Table, chain *nftables.Chain, tapName string) *nftables.Rule {
	return &nftables.Rule{Table: table, Chain: chain, Exprs: []expr.Any{
		&expr.Meta{Key: expr.MetaKeyOIFNAME, Register: 1},
		&expr.Cmp{Op: expr.CmpOpEq, Register: 1, Data: ifname(tapName)},
		&expr.Payload{DestRegister: 1, Base: expr.PayloadBaseNetworkHeader, Offset: 12, Len: 4},
		&expr.Bitwise{
			SourceRegister: 1,
			DestRegister:   1,
			Len:            4,
			Mask:           []byte{255, 0, 0, 0},
			Xor:            []byte{0, 0, 0, 0},
		},
		&expr.Cmp{Op: expr.CmpOpEq, Register: 1, Data: []byte{127, 0, 0, 0}},
		&expr.Masq{},
	}}
}

// ifname is an interface name as nftables compares it, padded to IFNAMSIZ.
func ifname(name string) []byte {
	b := make([]byte, unix.IFNAMSIZ)
	copy(b, name)

	return b
}

// sync puts the ports listening inside on 127.0.0.1 or a wildcard address in the set, and takes
// out the ones that stopped.
func (f *fallback) sync() error {
	listeners, err := sockdiag.Sockets()
	if err != nil {
		return err
	}

	listening := map[uint16]bool{}

	for _, l := range listeners {
		if l.Address.IsUnspecified() || l.Address == api.Localhost {
			listening[l.Port] = true
		}
	}

	var added, removed []nftables.SetElement

	for port := range listening {
		if !f.inside[port] {
			added = append(added, element(port))
		}
	}

	for port := range f.inside {
		if !listening[port] {
			removed = append(removed, element(port))
		}
	}

	if len(added) == 0 && len(removed) == 0 {
		return nil
	}

	if len(added) > 0 {
		if err := f.conn.SetAddElements(f.set, added); err != nil {
			return err
		}
	}

	if len(removed) > 0 {
		if err := f.conn.SetDeleteElements(f.set, removed); err != nil {
			return err
		}
	}

	if err := f.conn.Flush(); err != nil {
		return err
	}

	f.inside = listening

	return nil
}

// element is `port` as an element of the set.
func element(port uint16) nftables.SetElement {
	return nftables.SetElement{Key: binary.BigEndian.AppendUint16(nil, port)}
}

// run keeps the set in step with the ports listening inside, until stop.
func (f *fallback) run() {
	defer close(f.stopped)

	var logged time.Time

	ticker := time.NewTicker(fallbackInterval)
	defer ticker.Stop()

	for {
		select {
		case <-f.done:
			return
		case <-ticker.C:
		}

		if err := f.sync(); err != nil && time.Since(logged) > time.Minute {
			logged = time.Now()

			slog.Warn("update the ports listening inside", "err", err)
		}
	}
}
