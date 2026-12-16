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
	"syscall"

	"golang.org/x/sys/unix"
)

// The sizes of the kernel's inet_diag_req_v2 and inet_diag_msg, which x/sys doesn't define.
const (
	// sizeofInetDiagReqV2 is the size of an inet_diag_req_v2.
	sizeofInetDiagReqV2 = 56

	// sizeofInetDiagMsg is the size of an inet_diag_msg.
	sizeofInetDiagMsg = 72
)

// Listener is a listening TCP socket.
type Listener struct {
	// Address is the address the socket listens on.
	Address netip.Addr

	// Port is the port the socket listens on.
	Port uint16
}

// Listeners lists the listening TCP sockets in the caller's network namespace. It asks the kernel's
// socket diagnostics for listening sockets only, which, unlike reading /proc/net/tcp, doesn't walk
// the kernel's table of every connection. A host without IPv6 has only IPv4 sockets.
func Listeners() ([]Listener, error) {
	fd, err := unix.Socket(
		unix.AF_NETLINK,
		unix.SOCK_DGRAM|unix.SOCK_CLOEXEC,
		unix.NETLINK_SOCK_DIAG,
	)
	if err != nil {
		return nil, err
	}
	defer unix.Close(fd)

	var sockets []Listener

	for _, family := range []uint8{unix.AF_INET, unix.AF_INET6} {
		found, err := dump(fd, family)
		if family == unix.AF_INET6 &&
			(errors.Is(err, unix.EAFNOSUPPORT) || errors.Is(err, unix.ENOENT)) {
			continue
		}

		if err != nil {
			return nil, err
		}

		sockets = append(sockets, found...)
	}

	return sockets, nil
}

// dump lists the listening TCP sockets of `family`. It sends the kernel a netlink header, then an
// inet_diag_req_v2 asking for TCP sockets in the listen state.
func dump(fd int, family uint8) ([]Listener, error) {
	request := make([]byte, unix.SizeofNlMsghdr+sizeofInetDiagReqV2)
	binary.NativeEndian.PutUint32(request[0:], uint32(len(request)))
	binary.NativeEndian.PutUint16(request[4:], unix.SOCK_DIAG_BY_FAMILY)
	binary.NativeEndian.PutUint16(request[6:], unix.NLM_F_REQUEST|unix.NLM_F_DUMP)
	request[16] = family
	request[17] = unix.IPPROTO_TCP
	binary.NativeEndian.PutUint32(request[20:], 1<<unix.BPF_TCP_LISTEN)

	kernel := &unix.SockaddrNetlink{Family: unix.AF_NETLINK}
	if err := unix.Sendto(fd, request, 0, kernel); err != nil {
		return nil, err
	}

	var sockets []Listener

	buffer := make([]byte, 64<<10)

	for {
		n, _, err := unix.Recvfrom(fd, buffer, 0)
		if err != nil {
			return nil, err
		}

		messages, err := syscall.ParseNetlinkMessage(buffer[:n])
		if err != nil {
			return nil, err
		}

		for _, message := range messages {
			switch message.Header.Type {
			case unix.NLMSG_DONE:
				return sockets, nil
			case unix.NLMSG_ERROR:
				if len(message.Data) >= 4 {
					if errno := -int32(binary.NativeEndian.Uint32(message.Data)); errno != 0 {
						return nil, syscall.Errno(errno)
					}
				}

				return sockets, nil
			}

			socket, err := parse(message.Data)
			if err != nil {
				return nil, err
			}

			sockets = append(sockets, socket)
		}
	}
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

// Ports returns the sorted, distinct ports of sockets.
func Ports(sockets []Listener) []uint16 {
	ports := make([]uint16, 0, len(sockets))
	for _, socket := range sockets {
		ports = append(ports, socket.Port)
	}

	slices.Sort(ports)

	return slices.Compact(ports)
}
