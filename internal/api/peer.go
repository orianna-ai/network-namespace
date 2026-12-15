package api

import "fmt"

// Peer is the other end of a connection, outside the namespace. Exactly one field is set, and each
// kind has its own type, so a kind can take options of its own later.
type Peer struct {
	// Internet is public addresses, and the host's DNS resolvers.
	Internet *InternetPeer `json:"internet,omitempty"`

	// Host is the host's localhost.
	Host *HostPeer `json:"host,omitempty"`
}

// InternetPeer is public addresses, and the host's DNS resolvers.
type InternetPeer struct{}

// HostPeer is the host's localhost.
type HostPeer struct{}

// The kinds of peer, by name.
const (
	Internet = "internet"
	Host     = "host"
)

// ParsePeer parses a peer from the name of its kind.
func ParsePeer(kind string) (Peer, error) {
	switch kind {
	case Internet:
		return Peer{Internet: &InternetPeer{}}, nil
	case Host:
		return Peer{Host: &HostPeer{}}, nil
	default:
		return Peer{}, fmt.Errorf("peer %q: want %q or %q", kind, Internet, Host)
	}
}

// Kind is the name of the peer's kind, or "" if it has none or several.
func (p Peer) Kind() string {
	var kinds []string

	if p.Internet != nil {
		kinds = append(kinds, Internet)
	}

	if p.Host != nil {
		kinds = append(kinds, Host)
	}

	if len(kinds) != 1 {
		return ""
	}

	return kinds[0]
}
