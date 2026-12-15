// Package procnet lists listening TCP sockets from a network namespace's /proc/net tables.
package procnet

import (
	"encoding/hex"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

// Listener is a listening TCP socket.
type Listener struct {
	Address netip.Addr
	Port    uint16
}

// Listeners reads the listening sockets in dir's tcp and tcp6 tables, e.g. /proc/self/net for the
// calling process's network namespace.
func Listeners(dir string) ([]Listener, error) {
	var listeners []Listener
	for _, name := range []string{"tcp", "tcp6"} {
		table, err := os.ReadFile(filepath.Join(dir, name))
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return nil, err
		}
		listeners = append(listeners, Parse(table)...)
	}
	return listeners, nil
}

// Ports returns the sorted, distinct ports of listeners.
func Ports(listeners []Listener) []uint16 {
	var ports []uint16
	for _, listener := range listeners {
		if !slices.Contains(ports, listener.Port) {
			ports = append(ports, listener.Port)
		}
	}
	slices.Sort(ports)
	return ports
}

// Parse reads the listening sockets in a /proc/net/tcp or tcp6 table.
func Parse(table []byte) []Listener {
	var listeners []Listener
	for _, line := range strings.Split(string(table), "\n")[1:] {
		fields := strings.Fields(line)
		if len(fields) < 4 || fields[3] != "0A" {
			continue
		}

		address, port, ok := strings.Cut(fields[1], ":")
		if !ok {
			continue
		}
		ip, ok := parseAddress(address)
		if !ok {
			continue
		}
		n, err := strconv.ParseUint(port, 16, 16)
		if err != nil {
			continue
		}

		listeners = append(listeners, Listener{Address: ip, Port: uint16(n)})
	}
	return listeners
}

// parseAddress decodes an address as the tables print it: 32-bit words in host (little endian)
// byte order.
func parseAddress(field string) (netip.Addr, bool) {
	raw, err := hex.DecodeString(field)
	if err != nil || (len(raw) != 4 && len(raw) != 16) {
		return netip.Addr{}, false
	}
	for i := 0; i < len(raw); i += 4 {
		raw[i], raw[i+1], raw[i+2], raw[i+3] = raw[i+3], raw[i+2], raw[i+1], raw[i]
	}
	ip, ok := netip.AddrFromSlice(raw)
	return ip.Unmap(), ok
}
