// Package netstack gives a network namespace its outbound connections. The namespace routes
// everything through a TAP device; gVisor's TCP/IP stack terminates each TCP connection and UDP
// flow on the other side of it, and this package carries them on over ordinary sockets in the
// caller's network namespace.
package netstack

import (
	"errors"
	"fmt"
	"io"
	"log"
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
	nicID   = 1
	udpIdle = time.Minute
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
}

// Stack carries a namespace's outbound connections.
type Stack struct {
	config Config
	tap    *os.File
	stack  *stack.Stack
}

// Start serves the TAP device tap, whose other end is in the namespace. The device goes away when
// tap is closed, so the stack keeps it.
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
	for _, address := range append([]netip.Prefix{config.Gateway}, prefixes(config.Addresses, config.Gateway.Bits())...) {
		if err := s.stack.AddProtocolAddress(nicID, tcpip.ProtocolAddress{
			Protocol:          ipv4.ProtocolNumber,
			AddressWithPrefix: address,
		}, stack.AddressProperties{}); err != nil {
			return nil, fmt.Errorf("add address %s: %s", address, err)
		}
	}

	// Accept packets for every destination, and answer from it.
	if err := s.stack.SetPromiscuousMode(nicID, true); err != nil {
		return nil, fmt.Errorf("set promiscuous mode: %s", err)
	}
	if err := s.stack.SetSpoofing(nicID, true); err != nil {
		return nil, fmt.Errorf("set spoofing: %s", err)
	}
	s.stack.SetRouteTable([]tcpip.Route{{Destination: header.IPv4EmptySubnet, NIC: nicID}})

	s.stack.SetTransportProtocolHandler(tcp.ProtocolNumber, tcp.NewForwarder(s.stack, 0, 4096, s.forwardTCP).HandlePacket)
	s.stack.SetTransportProtocolHandler(udp.ProtocolNumber, udp.NewForwarder(s.stack, s.forwardUDP).HandlePacket)

	return s, nil
}

// Close stops the stack.
func (s *Stack) Close() {
	s.stack.Close()
	s.stack.Wait()
	s.tap.Close()
}

func prefixes(addresses []netip.Addr, bits int) []netip.Prefix {
	var result []netip.Prefix
	for _, address := range addresses {
		result = append(result, netip.PrefixFrom(address, bits))
	}
	return result
}

func (s *Stack) forwardTCP(request *tcp.ForwarderRequest) {
	id := request.ID()

	// Dial first, so that a refused connection reaches the namespace as a reset rather than as an
	// accepted connection that closes at once.
	upstream, err := s.config.Dial("tcp", id.Local)
	if err != nil {
		debugf("dial %s: %v", id.Local, err)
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

func (s *Stack) forwardUDP(request *udp.ForwarderRequest) bool {
	id := request.ID()

	upstream, err := s.config.Dial("udp", id.Local)
	if err != nil {
		debugf("dial %s: %v", id.Local, err)
		return true
	}

	var queue waiter.Queue
	endpoint, udpErr := request.CreateEndpoint(&queue)
	if udpErr != nil {
		upstream.Close()
		return true
	}
	conn := gonet.NewUDPConn(&queue, endpoint)

	go func() {
		defer conn.Close()
		defer upstream.Close()

		done := make(chan struct{}, 2)
		relay := func(dst, src net.Conn) {
			buffer := make([]byte, 65535)
			for {
				_ = src.SetReadDeadline(time.Now().Add(udpIdle))
				n, err := src.Read(buffer)
				if err != nil {
					break
				}
				if _, err := dst.Write(buffer[:n]); err != nil {
					break
				}
			}
			done <- struct{}{}
		}
		go relay(upstream, conn)
		go relay(conn, upstream)
		<-done
	}()
	return true
}

// Pipe copies between a and b until both directions finish, passing each half-close on.
func Pipe(a, b net.Conn) {
	done := make(chan struct{}, 2)
	copyHalf := func(dst, src net.Conn) {
		if _, err := io.Copy(dst, src); err != nil && !errors.Is(err, net.ErrClosed) {
			debugf("copy: %v", err)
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

// Debug turns on per-connection logging.
var Debug bool

func debugf(format string, args ...any) {
	if Debug {
		log.Printf(format, args...)
	}
}
