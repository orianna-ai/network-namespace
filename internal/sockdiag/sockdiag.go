//go:build linux

// Package sockdiag lists the listening TCP sockets in the caller's network namespace, over the
// kernel's sock_diag netlink interface.
package sockdiag

import (
	"encoding/binary"
	"errors"
	"fmt"
	"net/netip"
	"slices"

	"github.com/vishvananda/netlink/nl"
	"golang.org/x/sys/unix"
)

// The sizes of the kernel's inet_diag_req_v2 and inet_diag_msg, which x/sys doesn't define.
const (
	// sizeofInetDiagReqV2 is the size of an inet_diag_req_v2.
	sizeofInetDiagReqV2 = 56

	// sizeofInetDiagMsg is the size of an inet_diag_msg.
	sizeofInetDiagMsg = 72
)

// maxDumpAttempts is how many times a dump interrupted by a change to the sockets is tried.
const maxDumpAttempts = 5

// localhost is 127.0.0.1, where the localhost fallback sends connections inside.
var localhost = netip.AddrFrom4([4]byte{127, 0, 0, 1})

// Listener is a listening TCP socket.
type Listener struct {
	// Address is the address the socket listens on.
	Address netip.Addr `json:"address"`

	// Port is the port the socket listens on.
	Port uint16 `json:"port"`
}

// AcceptsLocalhost reports whether the socket accepts connections to 127.0.0.1 on its port: it
// listens there or on a wildcard address.
func (l Listener) AcceptsLocalhost() bool {
	return l.Address.IsUnspecified() || l.Address == localhost
}

// Listeners lists the listening TCP sockets in the caller's network namespace. It asks the kernel's
// socket diagnostics for listening sockets only, which, unlike reading /proc/net/tcp, doesn't walk
// the kernel's table of every connection. A host without IPv6 has only IPv4 sockets.
func Listeners() ([]Listener, error) {
	var listeners []Listener

	for _, family := range []uint8{unix.AF_INET, unix.AF_INET6} {
		found, err := dump(family)
		if family == unix.AF_INET6 &&
			(errors.Is(err, unix.EAFNOSUPPORT) || errors.Is(err, unix.ENOENT)) {
			continue
		}

		if err != nil {
			return nil, err
		}

		listeners = append(listeners, found...)
	}

	return listeners, nil
}

// dump lists the listening TCP sockets of `family`, trying again, up to maxDumpAttempts times, if
// a change to the sockets interrupts the dump.
func dump(family uint8) (listeners []Listener, err error) {
	for range maxDumpAttempts {
		listeners, err = dumpOnce(family)
		if !errors.Is(err, nl.ErrDumpInterrupted) {
			break
		}
	}

	return listeners, err
}

// dumpOnce lists the listening TCP sockets of `family` in one dump.
func dumpOnce(family uint8) ([]Listener, error) {
	request := nl.NewNetlinkRequest(nl.SOCK_DIAG_BY_FAMILY, unix.NLM_F_DUMP)
	request.AddData(&listenRequest{family: family})

	messages, err := request.Execute(unix.NETLINK_SOCK_DIAG, nl.SOCK_DIAG_BY_FAMILY)
	if err != nil {
		return nil, err
	}

	listeners := make([]Listener, 0, len(messages))

	for _, message := range messages {
		listener, err := parse(message)
		if err != nil {
			return nil, err
		}

		listeners = append(listeners, listener)
	}

	return listeners, nil
}

// listenRequest is an inet_diag_req_v2 asking for the TCP sockets of a family in the listen state.
type listenRequest struct {
	// family is the address family of the sockets, AF_INET or AF_INET6.
	family uint8
}

// Len is the size of an inet_diag_req_v2.
func (r *listenRequest) Len() int { return sizeofInetDiagReqV2 }

// Serialize is the request as the kernel reads it: its family, protocol and states, and an
// empty socket ID.
func (r *listenRequest) Serialize() []byte {
	b := make([]byte, r.Len())
	b[0] = r.family
	b[1] = unix.IPPROTO_TCP
	binary.NativeEndian.PutUint32(b[4:], 1<<unix.BPF_TCP_LISTEN)

	return b
}

// parse reads the address and port of an inet_diag_msg.
func parse(msg []byte) (Listener, error) {
	if len(msg) < sizeofInetDiagMsg {
		return Listener{}, fmt.Errorf("short inet_diag_msg: %d bytes", len(msg))
	}

	port := binary.BigEndian.Uint16(msg[4:])

	var address netip.Addr
	if msg[0] == unix.AF_INET {
		address = netip.AddrFrom4([4]byte(msg[8:12]))
	} else {
		address = netip.AddrFrom16([16]byte(msg[8:24])).Unmap()
	}

	return Listener{Address: address, Port: port}, nil
}

// Ports returns the sorted, distinct ports of `listeners`.
func Ports(listeners []Listener) []uint16 {
	ports := make([]uint16, 0, len(listeners))
	for _, listener := range listeners {
		ports = append(ports, listener.Port)
	}

	slices.Sort(ports)

	return slices.Compact(ports)
}
