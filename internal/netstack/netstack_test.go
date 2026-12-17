//go:build linux

package netstack

import (
	"errors"
	"io"
	"net"
	"net/netip"
	"os"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
	"gvisor.dev/gvisor/pkg/tcpip"
	"gvisor.dev/gvisor/pkg/tcpip/adapters/gonet"
	"gvisor.dev/gvisor/pkg/tcpip/header"
	"gvisor.dev/gvisor/pkg/tcpip/link/fdbased"
	"gvisor.dev/gvisor/pkg/tcpip/network/arp"
	"gvisor.dev/gvisor/pkg/tcpip/network/ipv4"
	"gvisor.dev/gvisor/pkg/tcpip/stack"
	"gvisor.dev/gvisor/pkg/tcpip/transport/tcp"
	"gvisor.dev/gvisor/pkg/tcpip/transport/udp"
)

var (
	// gateway is the stack's address, with the link's subnet.
	gateway = netip.MustParsePrefix("192.168.127.1/24")

	// inside is the namespace's address, on the other end of the link.
	inside = netip.MustParsePrefix("192.168.127.2/24")

	// allowed is a destination Dial carries to the test's echo servers.
	allowed = netip.MustParseAddr("203.0.113.1")

	// refused is a destination Dial refuses.
	refused = netip.MustParseAddr("203.0.113.2")
)

// TestStack checks that the stack carries the connections and flows Dial allows, answers those
// Answer answers, and refuses the rest at once: TCP with a reset, UDP with a port unreachable.
func TestStack(t *testing.T) {
	tcpEcho, udpEcho := echoTCP(t), echoUDP(t)

	tests := []struct {
		name        string
		network     string
		destination netip.AddrPort
		want        string
	}{
		{
			name:        "TCP carried",
			network:     "tcp",
			destination: netip.AddrPortFrom(allowed, 80),
			want:        "ping",
		},
		{
			name:        "TCP refused",
			network:     "tcp",
			destination: netip.AddrPortFrom(refused, 80),
			want:        "",
		},
		{
			name:        "UDP carried",
			network:     "udp",
			destination: netip.AddrPortFrom(allowed, 7),
			want:        "ping",
		},
		{
			name:        "UDP answered by Answer",
			network:     "udp",
			destination: netip.AddrPortFrom(allowed, 53),
			want:        "answer",
		},
		{
			name:        "UDP refused",
			network:     "udp",
			destination: netip.AddrPortFrom(refused, 7),
			want:        "",
		},
	}

	namespace := start(t, Options{
		Gateway: gateway,
		MTU:     1500,
		Dial: func(network string, destination netip.AddrPort) (net.Conn, error) {
			if destination.Addr() != allowed {
				return nil, errors.New("refused")
			}

			if network == "tcp" {
				return net.Dial(network, tcpEcho)
			}

			return net.Dial(network, udpEcho)
		},
		Answer: func(destination netip.AddrPort, _ []byte) []byte {
			if destination.Port() != 53 {
				return nil
			}

			return []byte("answer")
		},
	})

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got, err := exchange(namespace, test.network, test.destination, "ping")
			if test.want == "" {
				if !isRefused(err) {
					t.Errorf("exchange(%s) = %q, %v; want connection refused", test.destination,
						got, err)
				}

				return
			}

			if err != nil || got != test.want {
				t.Errorf("exchange(%s) = %q, %v; want %q", test.destination, got, err, test.want)
			}
		})
	}
}

// start starts a Stack with `options` on one end of a SOCK_SEQPACKET socket pair, and returns a
// second gVisor stack on the other end, which stands in for the namespace.
func start(t *testing.T, options Options) *stack.Stack {
	t.Helper()

	fds, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_SEQPACKET|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}

	s, err := Start(os.NewFile(uintptr(fds[0]), "tap"), options)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(s.Close)

	endpoint, err := fdbased.New(&fdbased.Options{
		FDs:            []int{fds[1]},
		MTU:            options.MTU,
		EthernetHeader: true,
		Address:        tcpip.LinkAddress("\x02\x00\x00\x00\x00\x02"),
	})
	if err != nil {
		t.Fatal(err)
	}

	namespace := stack.New(stack.Options{
		NetworkProtocols:   []stack.NetworkProtocolFactory{ipv4.NewProtocol, arp.NewProtocol},
		TransportProtocols: []stack.TransportProtocolFactory{tcp.NewProtocol, udp.NewProtocol},
	})

	t.Cleanup(func() {
		namespace.Close()
		namespace.Wait()
		unix.Close(fds[1])
	})

	if err := namespace.CreateNIC(nicID, endpoint); err != nil {
		t.Fatal(err)
	}

	if err := namespace.AddProtocolAddress(nicID, tcpip.ProtocolAddress{
		Protocol:          ipv4.ProtocolNumber,
		AddressWithPrefix: inside,
	}, stack.AddressProperties{}); err != nil {
		t.Fatal(err)
	}

	namespace.SetRouteTable([]tcpip.Route{{
		Destination: header.IPv4EmptySubnet,
		Gateway:     gateway.Addr(),
		NIC:         nicID,
	}})

	return namespace
}

// exchange sends `message` from `namespace` to `destination` over `network`, and returns the
// reply.
func exchange(
	namespace *stack.Stack,
	network string,
	destination netip.AddrPort,
	message string,
) (string, error) {
	conn, err := dial(namespace, network, destination)
	if err != nil {
		return "", err
	}
	defer conn.Close()

	if _, err := conn.Write([]byte(message)); err != nil {
		return "", err
	}

	return read(conn, time.Now().Add(2*time.Second))
}

// read reads a reply from `conn` until `deadline`. gonet's Read waits only for data, not for an
// ICMP error the endpoint got, so it reads in short waits, each of which returns such an error.
func read(conn net.Conn, deadline time.Time) (string, error) {
	reply := make([]byte, 64)

	for {
		if err := conn.SetReadDeadline(time.Now().Add(50 * time.Millisecond)); err != nil {
			return "", err
		}

		n, err := conn.Read(reply)

		netErr, ok := errors.AsType[net.Error](err)
		if ok && netErr.Timeout() && time.Now().Before(deadline) {
			continue
		}

		if err != nil {
			return "", err
		}

		return string(reply[:n]), nil
	}
}

// dial connects from `namespace` to `destination` over `network`.
func dial(namespace *stack.Stack, network string, destination netip.AddrPort) (net.Conn, error) {
	address := tcpip.FullAddress{NIC: nicID, Addr: destination.Addr(), Port: destination.Port()}
	if network == "tcp" {
		return gonet.DialTCP(namespace, address, ipv4.ProtocolNumber)
	}

	return gonet.DialUDP(namespace, nil, &address, ipv4.ProtocolNumber)
}

// isRefused reports whether `err` is gVisor's refused connection, which gonet passes on as text.
func isRefused(err error) bool {
	return err != nil && strings.Contains(err.Error(), (&tcpip.ErrConnectionRefused{}).String())
}

// echoTCP serves TCP on 127.0.0.1, echoing each connection's first read, and returns its address.
func echoTCP(t *testing.T) string {
	t.Helper()

	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { l.Close() })

	go func() {
		for {
			conn, err := l.Accept()
			if err != nil {
				return
			}

			buffer := make([]byte, 64)
			if n, err := conn.Read(buffer); err == nil {
				_, _ = conn.Write(buffer[:n])
			}

			conn.Close()
		}
	}()

	return l.Addr().String()
}

// echoUDP serves UDP on 127.0.0.1, echoing each datagram, and returns its address.
func echoUDP(t *testing.T) string {
	t.Helper()

	conn, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { conn.Close() })

	go func() {
		buffer := make([]byte, 64)

		for {
			n, from, err := conn.ReadFrom(buffer)
			if err != nil {
				return
			}

			_, _ = conn.WriteTo(buffer[:n], from)
		}
	}()

	return conn.LocalAddr().String()
}

// TestUDPFlowIdle checks that a UDP flow lasts while datagrams go either way, even if only one
// way, and ends once none has gone either way for its idle time.
func TestUDPFlowIdle(t *testing.T) {
	const idle = 200 * time.Millisecond

	tests := []struct {
		name     string
		sends    int
		wait     time.Duration
		wantOpen bool
	}{
		{name: "busy one way", sends: 12, wait: idle / 4, wantOpen: true},
		{name: "idle both ways", sends: 0, wait: 2 * idle, wantOpen: false},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			inside, namespace := net.Pipe()
			upstream, destination := net.Pipe()

			flow := newUDPFlow(inside, upstream, idle)
			t.Cleanup(flow.close)

			go flow.relayDatagrams(inside, upstream, nil)
			go flow.relayDatagrams(upstream, inside, nil)
			go func() { _, _ = io.Copy(io.Discard, destination) }()

			for range test.sends {
				if _, err := namespace.Write([]byte("ping")); err != nil {
					t.Fatalf("the flow ended while busy: %v", err)
				}

				time.Sleep(idle / 4)
			}

			time.Sleep(test.wait)

			_ = namespace.SetWriteDeadline(time.Now().Add(idle))

			_, err := namespace.Write([]byte("ping"))
			if open := err == nil; open != test.wantOpen {
				t.Errorf("open = %v (%v), want %v", open, err, test.wantOpen)
			}
		})
	}
}

// TestStartFailure checks that Start, failing once the stack has its NIC, returns an error and
// leaves none of gVisor's goroutines behind: a gateway on the broadcast address can't be enabled.
func TestStartFailure(t *testing.T) {
	before := gvisorGoroutines()

	fds, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_SEQPACKET|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}

	tap := os.NewFile(uintptr(fds[0]), "tap")

	t.Cleanup(func() {
		tap.Close()
		unix.Close(fds[1])
	})

	options := Options{Gateway: netip.MustParsePrefix("255.255.255.255/32"), MTU: 1500}

	if s, err := Start(tap, options); err == nil {
		s.Close()
		t.Fatal("Start succeeded with a gateway on the broadcast address")
	}

	deadline := time.Now().Add(time.Second)
	for gvisorGoroutines() > before && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}

	if after := gvisorGoroutines(); after > before {
		t.Errorf("%d of gVisor's goroutines outlived Start, want 0", after-before)
	}
}

// gvisorGoroutines counts the goroutines running gVisor's code.
func gvisorGoroutines() int {
	buffer := make([]byte, 1<<20)
	goroutines := strings.Split(string(buffer[:runtime.Stack(buffer, true)]), "\n\n")

	return len(slices.DeleteFunc(goroutines, func(goroutine string) bool {
		return !strings.Contains(goroutine, "gvisor.dev/gvisor/pkg/tcpip/")
	}))
}
