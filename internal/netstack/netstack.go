//go:build linux

// Package netstack gives a network namespace its outbound connections. The namespace routes
// everything through a TAP device; gVisor's TCP/IP stack terminates each TCP connection and UDP
// flow on the other side of it, and this package carries them on over ordinary sockets in the
// caller's network namespace.
package netstack

import (
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/netip"
	"os"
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
)

const (
	// nicID is the stack's one NIC, the TAP device.
	nicID = 1

	// udpIdle is how long a UDP flow lasts with no packets either way.
	udpIdle = time.Minute

	// udpLifetime is how long a UDP flow lasts however busy it is. The namespace's next packet
	// starts a new one, which the routes are checked against again.
	udpLifetime = 10 * time.Minute
)

// Config describes the namespace side of the link.
type Config struct {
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
	config Config

	// tap is the TAP device the stack serves, which goes away when it's closed.
	tap *os.File

	// stack is the userspace network stack on the gateway's side of the link.
	stack *stack.Stack
}

// Start serves the TAP device tap, whose other end is in the namespace. The device goes away when
// tap is closed, so the stack keeps it. The stack accepts packets for every destination, and
// answers from it, so it terminates every connection the namespace opens.
func Start(tap *os.File, config Config) (*Stack, error) {
	endpoint, err := fdbased.New(&fdbased.Options{
		FDs:            []int{int(tap.Fd())},
		MTU:            config.MTU,
		EthernetHeader: true,
		Address:        tcpip.LinkAddress("\x02\x00\x00\x00\x00\x01"),
	})
	if err != nil {
		return nil, err
	}

	s := &Stack{
		config: config,
		tap:    tap,
		stack: stack.New(stack.Options{
			NetworkProtocols:   []stack.NetworkProtocolFactory{ipv4.NewProtocol, arp.NewProtocol},
			TransportProtocols: []stack.TransportProtocolFactory{tcp.NewProtocol, udp.NewProtocol},
		}),
	}

	sack := tcpip.TCPSACKEnabled(true)
	if err := s.stack.SetTransportProtocolOption(tcp.ProtocolNumber, &sack); err != nil {
		return nil, fmt.Errorf("enable SACK: %s", err)
	}

	if err := s.stack.CreateNIC(nicID, endpoint); err != nil {
		return nil, fmt.Errorf("create NIC: %s", err)
	}

	addresses := append(
		[]netip.Prefix{config.Gateway},
		prefixes(config.Addresses, config.Gateway.Bits())...,
	)
	for _, address := range addresses {
		if err := s.stack.AddProtocolAddress(nicID, tcpip.ProtocolAddress{
			Protocol:          ipv4.ProtocolNumber,
			AddressWithPrefix: address,
		}, stack.AddressProperties{}); err != nil {
			return nil, fmt.Errorf("add address %s: %s", address, err)
		}
	}

	if err := s.stack.SetPromiscuousMode(nicID, true); err != nil {
		return nil, fmt.Errorf("set promiscuous mode: %s", err)
	}

	if err := s.stack.SetSpoofing(nicID, true); err != nil {
		return nil, fmt.Errorf("set spoofing: %s", err)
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

	return s, nil
}

// Close stops the stack.
func (s *Stack) Close() {
	s.stack.Close()
	s.stack.Wait()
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

	upstream, err := s.config.Dial("tcp", id.Local)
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

	Pipe(conn, upstream)
}

// forwardUDP carries a UDP flow the namespace opens to where it may go, until it's idle or old. It
// returns false for a flow it can't carry, so that gVisor answers the datagram with an ICMP port
// unreachable, as forwardTCP answers a refused connection with a reset, and the namespace's
// client fails at once rather than waiting for a reply.
func (s *Stack) forwardUDP(request *udp.ForwarderRequest) bool {
	id := request.ID()

	upstream, err := s.config.Dial("udp", id.Local)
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

	conn := gonet.NewUDPConn(&queue, endpoint)

	go func() {
		defer conn.Close()
		defer upstream.Close()

		expired := time.AfterFunc(udpLifetime, func() {
			conn.Close()
			upstream.Close()
		})
		defer expired.Stop()

		done := make(chan struct{}, 2)

		relay := func(dst, src net.Conn, answer func([]byte) []byte) {
			buffer := make([]byte, 65535)

			for {
				_ = src.SetReadDeadline(time.Now().Add(udpIdle))

				n, err := src.Read(buffer)
				if err != nil {
					break
				}

				out, to := buffer[:n], dst
				if reply := answer(out); reply != nil {
					out, to = reply, src
				}

				if _, err := to.Write(out); err != nil {
					break
				}
			}

			done <- struct{}{}
		}
		go relay(upstream, conn, s.answer(id.Local))
		go relay(conn, upstream, func([]byte) []byte { return nil })

		<-done
	}()

	return true
}

// answer is how the stack answers the namespace's datagrams to `destination` itself, as
// Config.Answer says.
func (s *Stack) answer(destination netip.AddrPort) func([]byte) []byte {
	return func(datagram []byte) []byte {
		if s.config.Answer == nil {
			return nil
		}

		return s.config.Answer(destination, datagram)
	}
}

// Pipe copies between a and b until both directions finish, passing each half-close on.
func Pipe(a, b net.Conn) {
	done := make(chan struct{}, 2)

	copyHalf := func(dst, src net.Conn) {
		if _, err := io.Copy(dst, src); err != nil && !errors.Is(err, net.ErrClosed) {
			slog.Debug("copy", "err", err)
		}

		if closer, ok := dst.(interface{ CloseWrite() error }); ok {
			_ = closer.CloseWrite()
		} else {
			dst.Close()
		}

		done <- struct{}{}
	}
	go copyHalf(a, b)
	go copyHalf(b, a)

	<-done
	<-done
}
