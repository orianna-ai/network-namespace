package procnet

import (
	"net/netip"
	"slices"
	"testing"
)

func TestParse(t *testing.T) {
	table := []byte(`  sl  local_address rem_address   st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode
   0: 0100007F:0BB8 00000000:0000 0A 00000000:00000000 00:00000000 00000000  1000        0 1 1 0000000000000000 100 0 0 10 0
   1: 00000000:3039 00000000:0000 0A 00000000:00000000 00:00000000 00000000  1000        0 2 1 0000000000000000 100 0 0 10 0
   2: 0100007F:0BB8 0100007F:D431 01 00000000:00000000 00:00000000 00000000  1000        0 3 1 0000000000000000 20 4 30 10 -1
`)
	table6 := []byte(`  sl  local_address                         remote_address                        st
   0: 00000000000000000000000001000000:1F90 00000000000000000000000000000000:0000 0A 00000000:00000000
`)

	got := append(Parse(table), Parse(table6)...)
	want := []Listener{
		{Address: netip.MustParseAddr("127.0.0.1"), Port: 3000},
		{Address: netip.MustParseAddr("0.0.0.0"), Port: 12345},
		{Address: netip.MustParseAddr("::1"), Port: 8080},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("Parse() = %v, want %v", got, want)
	}
	if ports := Ports(append(got, got...)); !slices.Equal(ports, []uint16{3000, 8080, 12345}) {
		t.Fatalf("Ports() = %v", ports)
	}
}
