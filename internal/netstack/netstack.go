//go:build linux

// Package netstack gives a network namespace its outbound connections. The namespace routes
// everything through a TAP device; gVisor's TCP/IP stack terminates each TCP connection and UDP
// flow on the other side of it, and this package carries them on over ordinary sockets in the
// caller's network namespace.
package netstack

import (
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/netip"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"gvisor.dev/gvisor/pkg/tcpip"
	"gvisor.dev/gvisor/pkg/tcpip/adapters/gonet"
	"gvisor.dev/gvisor/pkg/tcpip/header"
	"gvisor.dev/gvisor/pkg/tcpip/link/fdbased"
	"gvisor.dev/gvisor/pkg/tcpip/network/arp"
	"gvisor.dev/gvisor/pkg/tcpip/network/ipv4"
	"gvisor.dev/gvisor/pkg/tcpip/stack"
	"gvisor.dev/gvisor/pkg/tcpip/transport/tcp"
	"gvisor.dev/gvisor/pkg/tcpip/transport/udp"
	"gvisor.dev/gvisor/pkg/waiter"

	"github.com/orianna-ai/network-namespace/internal/tcpproxy"
)

const (
	// nicID is the stack's one NIC, the TAP device.
	nicID = 1

	// udpIdle is how long a UDP flow lasts with no datagrams either way.
	udpIdle = time.Minute

	// udpLifetime is how long a UDP flow lasts however busy it is. The namespace's next packet
	// starts a new one, which the routes are checked against again.
	udpLifetime = 10 * time.Minute
)

// Options describe the namespace side of the link.
type Options struct {
	// Gateway is the address the namespace routes through, with its subnet.
	Gateway netip.Prefix

	// Addresses are other addresses on the gateway's side of the link.
	Addresses []netip.Addr

	// MTU is the TAP device's MTU.
	MTU uint32

	// Dial opens the connection the namespace opened to a destination, over "tcp" or "udp", or
	// fails if it may not.
	Dial func(network string, destination netip.AddrPort) (net.Conn, error)

	// Answer answers a UDP datagram the namespace sends to a destination itself, in place of
	// forwarding it, if it returns a reply. It may be nil.
	Answer func(destination netip.AddrPort, datagram []byte) []byte
}

// Stack carries a namespace's outbound connections.
type Stack struct {
	// config is how the stack was started.
	options Options

	// tap is the TAP device the stack serves, which goes away when it's closed.
	tap *os.File

	// stack is the userspace network stack on the gateway's side of the link.
	stack *stack.Stack
}

// linkAddress is the MAC address of the stack's end of the TAP device, a locally administered one.
const linkAddress = tcpip.LinkAddress("\x02\x00\x00\x00\x00\x01")

// Start serves the TAP device tap, whose other end is in the namespace. The device goes away when
// tap is closed, so the stack keeps it. The stack accepts packets for every destination, and
// answers from it, so it terminates every connection the namespace opens.
func Start(tap *os.File, options Options) (*Stack, error) {
	endpoint, err := fdbased.New(&fdbased.Options{
		FDs:            []int{int(tap.Fd())},
		MTU:            options.MTU,
		EthernetHeader: true,
		Address:        linkAddress,
	})
	if err != nil {
		return nil, err
	}

	s := &Stack{
		options: options,
		tap:     tap,
		stack: stack.New(stack.Options{
			NetworkProtocols:   []stack.NetworkProtocolFactory{ipv4.NewProtocol, arp.NewProtocol},
			TransportProtocols: []stack.TransportProtocolFactory{tcp.NewProtocol, udp.NewProtocol},
		}),
	}

	if err := s.configure(endpoint); err != nil {
		s.stack.Destroy()
		return nil, err
	}

	return s, nil
}

// configure gives the stack its NIC on `endpoint`, with the gateway's addresses, accepting and
// answering for every destination, and forwards the TCP connections and UDP flows it terminates.
// The NIC's goroutine reads the TAP device from when it's created until the stack is destroyed,
// so it's created disabled and enabled once the rest is set. It's created first, as the endpoint's
// goroutines start with it and only stop once it's attached to the stack, which Start then
// destroys if a later step fails.
func (s *Stack) configure(endpoint stack.LinkEndpoint) error {
	err := s.stack.CreateNICWithOptions(nicID, endpoint, stack.NICOptions{Disabled: true})
	if err != nil {
		return fmt.Errorf("create NIC: %s", err)
	}

	sack := tcpip.TCPSACKEnabled(true)
	if err := s.stack.SetTransportProtocolOption(tcp.ProtocolNumber, &sack); err != nil {
		return fmt.Errorf("enable SACK: %s", err)
	}

	if err := s.addAddresses(); err != nil {
		return err
	}

	if err := s.stack.SetPromiscuousMode(nicID, true); err != nil {
		return fmt.Errorf("set promiscuous mode: %s", err)
	}

	if err := s.stack.SetSpoofing(nicID, true); err != nil {
		return fmt.Errorf("set spoofing: %s", err)
	}

	s.stack.SetRouteTable([]tcpip.Route{{Destination: header.IPv4EmptySubnet, NIC: nicID}})
	s.stack.SetTransportProtocolHandler(
		tcp.ProtocolNumber,
		tcp.NewForwarder(s.stack, 0, 4096, s.forwardTCP).HandlePacket,
	)
	s.stack.SetTransportProtocolHandler(
		udp.ProtocolNumber,
		udp.NewForwarder(s.stack, s.forwardUDP).HandlePacket,
	)

	if err := s.stack.EnableNIC(nicID); err != nil {
		return fmt.Errorf("enable NIC: %s", err)
	}

	return nil
}

// addAddresses gives the NIC the gateway's address and the other addresses on its side of the
// link, all in the gateway's subnet.
func (s *Stack) addAddresses() error {
	addresses := append(
		[]netip.Prefix{s.options.Gateway},
		prefixes(s.options.Addresses, s.options.Gateway.Bits())...,
	)
	for _, address := range addresses {
		if err := s.stack.AddProtocolAddress(nicID, tcpip.ProtocolAddress{
			Protocol:          ipv4.ProtocolNumber,
			AddressWithPrefix: address,
		}, stack.AddressProperties{}); err != nil {
			return fmt.Errorf("add address %s: %s", address, err)
		}
	}

	return nil
}

// Close stops the stack and closes the TAP device.
func (s *Stack) Close() {
	s.stack.Destroy()
	s.tap.Close()
}

// prefixes are `addresses`, each with the prefix length `bits`.
func prefixes(addresses []netip.Addr, bits int) []netip.Prefix {
	result := make([]netip.Prefix, 0, len(addresses))
	for _, address := range addresses {
		result = append(result, netip.PrefixFrom(address, bits))
	}

	return result
}

// forwardTCP carries a TCP connection the namespace opens to where it may go. It dials first, so
// that a refused connection reaches the namespace as a reset rather than as an accepted
// connection that closes at once.
func (s *Stack) forwardTCP(request *tcp.ForwarderRequest) {
	id := request.ID()

	upstream, err := s.options.Dial("tcp", id.Local)
	if err != nil {
		slog.Debug("dial", "destination", id.Local, "err", err)
		request.Complete(true)

		return
	}
	defer upstream.Close()

	var queue waiter.Queue

	endpoint, tcpErr := request.CreateEndpoint(&queue)
	if tcpErr != nil {
		request.Complete(true)
		return
	}

	request.Complete(false)
	endpoint.SocketOptions().SetKeepAlive(true)

	conn := gonet.NewTCPConn(&queue, endpoint)
	defer conn.Close()

	tcpproxy.Pipe(conn, upstream)
}

// forwardUDP carries a UDP flow the namespace opens to where it may go, until it's idle or old. It
// returns false for a flow it can't carry, so that gVisor answers the datagram with an ICMP port
// unreachable, as forwardTCP answers a refused connection with a reset, and the namespace's
// client fails at once rather than waiting for a reply.
func (s *Stack) forwardUDP(request *udp.ForwarderRequest) bool {
	id := request.ID()

	upstream, err := s.options.Dial("udp", id.Local)
	if err != nil {
		slog.Debug("dial", "destination", id.Local, "err", err)
		return false
	}

	var queue waiter.Queue

	endpoint, udpErr := request.CreateEndpoint(&queue)
	if udpErr != nil {
		upstream.Close()
		return false
	}

	go s.carryUDP(gonet.NewUDPConn(&queue, endpoint), upstream, id.Local)

	return true
}

// carryUDP carries the datagrams of a flow to `destination` between `inside`, the namespace's
// end, and `upstream`, until it's idle or old. It relays the namespace's datagrams itself, and
// answers those Options.Answer answers in place of forwarding them.
func (s *Stack) carryUDP(inside, upstream net.Conn, destination netip.AddrPort) {
	flow := newUDPFlow(inside, upstream, udpIdle)

	expired := time.AfterFunc(udpLifetime, flow.close)
	defer expired.Stop()

	var answer func([]byte) []byte
	if s.options.Answer != nil {
		answer = func(datagram []byte) []byte { return s.options.Answer(destination, datagram) }
	}

	go flow.relayDatagrams(inside, upstream, nil)

	flow.relayDatagrams(upstream, inside, answer)
}

// datagramBuffers hold buffers for the largest UDP datagram, which the relays of flows that have
// ended pass on to new ones rather than each allocating 64 KiB.
var datagramBuffers = sync.Pool{New: func() any { return new(make([]byte, 65535)) }}

// udpFlow is a UDP flow between the namespace and a destination, which ends once no datagram has
// gone either way for its idle time.
type udpFlow struct {
	// inside is the namespace's end of the flow.
	inside net.Conn

	// upstream is the destination's end of the flow.
	upstream net.Conn

	// idle is how long the flow lasts with no datagrams either way.
	idle time.Duration

	// lastActive is when a datagram last went either way, in Unix nanoseconds.
	lastActive atomic.Int64
}

// newUDPFlow is a flow between `inside` and `upstream` that ends once it's `idle` that long.
func newUDPFlow(inside, upstream net.Conn, idle time.Duration) *udpFlow {
	f := &udpFlow{inside: inside, upstream: upstream, idle: idle}
	f.lastActive.Store(time.Now().UnixNano())

	return f
}

// close ends the flow, which stops both relays.
func (f *udpFlow) close() {
	f.inside.Close()
	f.upstream.Close()
}

// relayDatagrams copies datagrams from `src` to `dst` until the flow ends, and then ends it. If
// `answer` is set and returns a reply to a datagram, the reply goes back to `src` in its place.
func (f *udpFlow) relayDatagrams(dst, src net.Conn, answer func([]byte) []byte) {
	defer f.close()

	if err := src.SetReadDeadline(time.Now().Add(f.idle)); err != nil {
		return
	}

	buffer := datagramBuffers.Get().(*[]byte)
	defer datagramBuffers.Put(buffer)

	for {
		n, err := f.read(src, *buffer)
		if err != nil {
			return
		}

		out, to := (*buffer)[:n], dst
		if answer != nil {
			if reply := answer(out); reply != nil {
				out, to = reply, src
			}
		}

		if _, err := to.Write(out); err != nil {
			return
		}
	}
}

// read reads a datagram from `src`, waiting as long as the flow has carried a datagram either way
// within its idle time. When `src`'s read deadline passes, it moves it on to the flow's idle time
// after it was last active, rather than setting one for each datagram.
func (f *udpFlow) read(src net.Conn, buffer []byte) (int, error) {
	for {
		n, err := src.Read(buffer)
		if err == nil {
			f.lastActive.Store(time.Now().UnixNano())
			return n, nil
		}

		if netErr, ok := errors.AsType[net.Error](err); !ok || !netErr.Timeout() {
			return 0, err
		}

		deadline := time.Unix(0, f.lastActive.Load()).Add(f.idle)
		if !time.Now().Before(deadline) {
			return 0, err
		}

		if err := src.SetReadDeadline(deadline); err != nil {
			return 0, err
		}
	}
}
