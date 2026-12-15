package api

import (
	"fmt"
	"strings"
)

// Peer is the other end of a connection, outside the namespace. Exactly one field is set, and each
// kind has its own type, so a kind can take options of its own later.
type Peer struct {
	// Internet is public addresses, and the host's DNS resolvers.
	Internet *InternetPeer `json:"internet,omitempty"`

	// Host is the host's localhost.
	Host *HostPeer `json:"host,omitempty"`

	// Docker is a Docker daemon, served inside on localhost with DOCKER_HOST set to it. Containers
	// publish their ports on the peer's address, and those ports reach localhost inside, so two
	// namespaces can publish the same ports. A rule with it has no other peers, and its one port,
	// if any, moves the API from 2375 inside.
	Docker *DockerPeer `json:"docker,omitempty"`
}

// InternetPeer is public addresses, and the host's DNS resolvers.
type InternetPeer struct{}

// HostPeer is the host's localhost.
type HostPeer struct{}

// DockerPeer is a Docker daemon.
type DockerPeer struct {
	// Address is the namespace's own address on the host, where its containers publish ports.
	Address string `json:"address"`

	// Upstream is the Docker daemon, as host:port, 127.0.0.1:2375 if empty.
	Upstream string `json:"upstream,omitempty"`
}

// The kinds of peer, by name.
const (
	Internet = "internet"
	Host     = "host"
	Docker   = "docker"
)

// ParsePeer parses a peer from the name of its kind: internet, host or docker=ADDRESS.
func ParsePeer(s string) (Peer, error) {
	kind, option, _ := strings.Cut(s, "=")

	switch {
	case kind == Internet && option == "":
		return Peer{Internet: &InternetPeer{}}, nil
	case kind == Host && option == "":
		return Peer{Host: &HostPeer{}}, nil
	case kind == Docker && option != "":
		return Peer{Docker: &DockerPeer{Address: option}}, nil
	default:
		return Peer{}, fmt.Errorf("peer %q: want %q, %q or %s=ADDRESS", s, Internet, Host, Docker)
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

	if p.Docker != nil {
		kinds = append(kinds, Docker)
	}

	if len(kinds) != 1 {
		return ""
	}

	return kinds[0]
}
