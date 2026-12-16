package netns

import (
	"encoding/binary"
	"fmt"
	"log/slog"
	"net/netip"
	"os"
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
	conn   *nftables.Conn
	table  *nftables.Table
	set    *nftables.Set
	inside map[uint16]bool

	done    chan struct{}
	stopped chan struct{}
}

// startFallback installs the fallback and keeps its set in step until stop.
func startFallback(tapName string, target netip.Addr) (*fallback, error) {
	f, err := setUpFallback(tapName, target)
	if err != nil {
		return nil, err
	}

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

func (f *fallback) remove() error {
	f.conn.DelTable(f.table)

	return f.conn.Flush()
}

// setUpFallback lets connections to 127.0.0.1 leave through `tapName` and installs the NAT rules
// that send them to `target`.
func setUpFallback(tapName string, target netip.Addr) (*fallback, error) {
	// A packet from 127.0.0.1 may not leave through another interface, nor its reply come back,
	// unless the namespace routes loopback addresses.
	const routeLocalnet = "/proc/sys/net/ipv4/conf/all/route_localnet"
	if err := os.WriteFile(routeLocalnet, []byte("1"), 0); err != nil {
		return nil, fmt.Errorf("route loopback addresses: %w", err)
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

	// meta mark != insideMark ip daddr 127.0.0.1 tcp dport != @inside dnat to target
	conn.AddRule(&nftables.Rule{Table: table, Chain: output, Exprs: []expr.Any{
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
	}})

	postrouting := conn.AddChain(&nftables.Chain{
		Name:     "postrouting",
		Table:    table,
		Type:     nftables.ChainTypeNAT,
		Hooknum:  nftables.ChainHookPostrouting,
		Priority: nftables.ChainPriorityNATSource,
	})

	// oifname tapName ip saddr 127.0.0.0/8 masquerade
	conn.AddRule(&nftables.Rule{Table: table, Chain: postrouting, Exprs: []expr.Any{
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
	}})

	if err := conn.Flush(); err != nil {
		return nil, fmt.Errorf("install the NAT rules: %w", err)
	}

	return &fallback{
		conn:    conn,
		table:   table,
		set:     set,
		inside:  map[uint16]bool{},
		done:    make(chan struct{}),
		stopped: make(chan struct{}),
	}, nil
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
		if l.Address.IsUnspecified() || l.Address == netip.AddrFrom4([4]byte{127, 0, 0, 1}) {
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
