//go:build linux

package netns

import (
	"encoding/binary"
	"fmt"
	"net/netip"

	"github.com/google/nftables"
	"github.com/google/nftables/expr"
	"golang.org/x/sys/unix"

	"github.com/orianna-ai/network-namespace/internal/dnsfilter"
)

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
		Priority: new(*nftables.ChainPriorityNATDest - 1),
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
		&expr.Cmp{
			Op:       expr.CmpOpEq,
			Register: 1,
			Data:     binary.BigEndian.AppendUint16(nil, dnsfilter.Port),
		},
		&expr.Immediate{Register: 1, Data: target.AsSlice()},
		&expr.NAT{Type: expr.NATTypeDestNAT, Family: unix.NFPROTO_IPV4, RegAddrMin: 1},
	}}
}
