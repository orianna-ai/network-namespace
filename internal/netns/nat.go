//go:build linux

package netns

import (
	"github.com/google/nftables"
	"github.com/google/nftables/expr"
	"golang.org/x/sys/unix"
)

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
