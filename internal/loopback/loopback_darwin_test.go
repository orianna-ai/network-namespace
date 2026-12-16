package loopback

import (
	"errors"
	"net"
	"net/netip"
	"slices"
	"testing"

	"golang.org/x/sys/unix"

	"github.com/orianna-ai/network-namespace/internal/paths"
)

// These tests need two lo0 aliases besides 127.0.0.1, as
// sudo scripts/macos-loopback-aliases.sh 2 adds.

// TestAliases checks which of an interface's addresses are aliases: IPv4 loopback addresses but
// 127.0.0.1, in order.
func TestAliases(t *testing.T) {
	addrs := []net.Addr{
		&net.IPNet{IP: net.ParseIP("127.0.0.3"), Mask: net.CIDRMask(8, 32)},
		&net.IPNet{IP: net.ParseIP("127.0.0.1"), Mask: net.CIDRMask(8, 32)},
		&net.IPNet{IP: net.ParseIP("::1"), Mask: net.CIDRMask(128, 128)},
		&net.IPNet{IP: net.ParseIP("fe80::1"), Mask: net.CIDRMask(64, 128)},
		&net.IPNet{IP: net.ParseIP("127.0.0.2"), Mask: net.CIDRMask(32, 32)},
	}

	want := []netip.Addr{netip.MustParseAddr("127.0.0.2"), netip.MustParseAddr("127.0.0.3")}
	if got := aliases(addrs); !slices.Equal(got, want) {
		t.Errorf("aliases = %v, want %v", got, want)
	}
}

// TestReserve checks that two namespaces get different aliases, and that one released is taken
// again.
func TestReserve(t *testing.T) {
	needAliases(t, 2)

	root := paths.Root(t.TempDir())

	first, firstLock, err := Reserve(root)
	if err != nil {
		t.Fatal(err)
	}

	second, secondLock, err := Reserve(root)
	if err != nil {
		t.Fatal(err)
	}
	defer secondLock.Close()

	if first == second {
		t.Fatalf("both namespaces got %s", first)
	}

	if err := firstLock.Close(); err != nil {
		t.Fatal(err)
	}

	again, againLock, err := Reserve(root)
	if err != nil {
		t.Fatal(err)
	}
	defer againLock.Close()

	if again != first {
		t.Errorf("after %s was released, Reserve took %s", first, again)
	}
}

// TestReserveRunsOut checks that Reserve says how to add aliases once every one is taken.
func TestReserveRunsOut(t *testing.T) {
	ips := needAliases(t, 1)
	root := paths.Root(t.TempDir())

	for range ips {
		_, lock, err := Reserve(root)
		if err != nil {
			t.Fatal(err)
		}
		defer lock.Close()
	}

	if _, _, err := Reserve(root); !errors.Is(err, ErrNoAlias) {
		t.Errorf("Reserve with every alias taken: %v, want %v", err, ErrNoAlias)
	}
}

// TestIsBound checks that IsBound sees a socket bound to an alias's port, and not one bound to
// every address on that port, nor a port nothing is bound to.
func TestIsBound(t *testing.T) {
	ip := needAliases(t, 1)[0]

	tests := []struct {
		name       string
		listen     string
		socketType int
		want       bool
	}{
		{name: "TCP on the alias", listen: ip.String(), socketType: unix.SOCK_STREAM, want: true},
		{name: "TCP on every address", listen: "0.0.0.0", socketType: unix.SOCK_STREAM},
		{name: "TCP on 127.0.0.1", listen: "127.0.0.1", socketType: unix.SOCK_STREAM},
		{name: "UDP on the alias", listen: ip.String(), socketType: unix.SOCK_DGRAM, want: true},
		{name: "nothing", socketType: unix.SOCK_STREAM},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			port := bindAt(t, test.listen, test.socketType)

			if got := IsBound(netip.AddrPortFrom(ip, port), test.socketType); got != test.want {
				t.Errorf("IsBound = %v, want %v", got, test.want)
			}
		})
	}
}

// bindAt binds a socket of `socketType` to a free port on `ip`, until the test ends, and returns
// the port. With no `ip`, it binds nothing, and returns a port that was free.
func bindAt(t *testing.T, ip string, socketType int) uint16 {
	t.Helper()

	network, address := "tcp", ip+":0"
	if ip == "" {
		address = "127.0.0.1:0"
	}

	if socketType == unix.SOCK_DGRAM {
		conn, err := net.ListenPacket("udp", address)
		if err != nil {
			t.Fatal(err)
		}

		t.Cleanup(func() { conn.Close() })

		return uint16(conn.LocalAddr().(*net.UDPAddr).Port)
	}

	listener, err := net.Listen(network, address)
	if err != nil {
		t.Fatal(err)
	}

	port := uint16(listener.Addr().(*net.TCPAddr).Port)

	if ip == "" {
		listener.Close()
	} else {
		t.Cleanup(func() { listener.Close() })
	}

	return port
}

// needAliases returns lo0's aliases, and skips the test unless it has `n` of them.
func needAliases(t *testing.T, n int) []netip.Addr {
	t.Helper()

	ips, err := Aliases()
	if err != nil || len(ips) < n {
		t.Skipf("needs %d lo0 aliases, as sudo scripts/macos-loopback-aliases.sh adds: %v", n, err)
	}

	return ips
}
