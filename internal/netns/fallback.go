//go:build linux

package netns

import (
	"encoding/binary"
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"slices"
	"time"

	"github.com/google/nftables"
	"github.com/google/nftables/expr"
	"golang.org/x/sys/unix"

	"github.com/orianna-ai/network-namespace/internal/sockdiag"
)

// fallbackInterval is how often the helper looks for ports the command started or stopped
// listening on. The set it keeps is only a fast path: a connection to a port the command just
// started listening on goes to the daemon, which finds the listener and carries it back in.
const fallbackInterval = 250 * time.Millisecond

// insideMark marks the helper's own connections inside, which the NAT rule leaves alone.
const insideMark = 0x6e6e

// fallback sends TCP connections to 127.0.0.1 inside the namespace to an address on the gateway's
// side, unless something inside listens on the port. It keeps an nftables set of the ports
// listening inside, which the NAT rule leaves alone.
type fallback struct {
	// conn is the nftables connection the fallback changes its table through.
	conn *nftables.Conn

	// tapName names the TAP device the fallback's connections leave through.
	tapName string

	// table holds the fallback's NAT rules and set.
	table *nftables.Table

	// set holds the ports listening inside, which the NAT rule leaves alone.
	set *nftables.Set

	// ports are the ports in the set.
	ports map[uint16]bool

	// keepLocalnet keeps the namespace routing loopback addresses after stop, for the DNS rules.
	keepLocalnet bool

	// done is closed to stop keeping the set.
	done chan struct{}

	// stopped is closed once the set is no longer kept.
	stopped chan struct{}
}

// startFallback installs the fallback `options` describe and keeps its set in step until stop.
func startFallback(options Options) (*fallback, error) {
	f, err := setupFallback(tapName, options.LocalhostFallback)
	if err != nil {
		return nil, err
	}

	f.keepLocalnet = len(options.Resolvers) > 0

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

	return errors.Join(err, setRouteLocalnet(f.tapName, false))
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
		tapName: tapName,
		conn:    conn,
		table:   table,
		set:     set,
		ports:   map[uint16]bool{},
		done:    make(chan struct{}),
		stopped: make(chan struct{}),
	}, nil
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

// sync puts the ports listening inside on 127.0.0.1 or a wildcard address in the set, and takes
// out the ones that stopped.
func (f *fallback) sync() error {
	listeners, err := sockdiag.Listeners()
	if err != nil {
		return err
	}

	listening := map[uint16]bool{}

	for _, l := range listeners {
		if l.AcceptsLocalhost() {
			listening[l.Port] = true
		}
	}

	added, removed := diff(f.ports, listening)
	if len(added) == 0 && len(removed) == 0 {
		return nil
	}

	if len(added) > 0 {
		if err := f.conn.SetAddElements(f.set, elements(added)); err != nil {
			return err
		}
	}

	if len(removed) > 0 {
		if err := f.conn.SetDeleteElements(f.set, elements(removed)); err != nil {
			return err
		}
	}

	if err := f.conn.Flush(); err != nil {
		return err
	}

	f.ports = listening

	return nil
}

// diff returns the ports in `new` that aren't in `old`, and those in `old` that aren't in `new`,
// each sorted.
func diff(old, new map[uint16]bool) (added, removed []uint16) {
	for port := range new {
		if !old[port] {
			added = append(added, port)
		}
	}

	for port := range old {
		if !new[port] {
			removed = append(removed, port)
		}
	}

	slices.Sort(added)
	slices.Sort(removed)

	return added, removed
}

// elements are `ports` as elements of the set.
func elements(ports []uint16) []nftables.SetElement {
	result := make([]nftables.SetElement, 0, len(ports))
	for _, port := range ports {
		result = append(result, nftables.SetElement{Key: binary.BigEndian.AppendUint16(nil, port)})
	}

	return result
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
