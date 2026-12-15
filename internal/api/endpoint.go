package api

import (
	"fmt"
	"strconv"
	"strings"
)

// Endpoint is one end of a route. Exactly one field is set, and each kind has its own type, with
// options of its own.
type Endpoint struct {
	// Namespace is the namespace itself.
	Namespace *NamespaceEndpoint `json:"namespace,omitempty"`

	// Host is the host the namespace runs on.
	Host *HostEndpoint `json:"host,omitempty"`

	// Internet is public addresses, and the host's DNS resolvers.
	Internet *InternetEndpoint `json:"internet,omitempty"`

	// Docker is a Docker daemon, served inside the namespace. Containers publish their ports on its
	// address, and those ports reach localhost inside, so two namespaces can publish the same ports.
	Docker *DockerEndpoint `json:"docker,omitempty"`
}

// NamespaceEndpoint is the namespace itself.
type NamespaceEndpoint struct {
	// Port is the port on localhost inside, every port if 0.
	Port uint16 `json:"port,omitempty"`
}

// HostEndpoint is the host the namespace runs on.
type HostEndpoint struct {
	// Port is the port on the host. Into the namespace, 0 listens on a free one; out of it, 0 is
	// the same port as inside.
	Port uint16 `json:"port,omitempty"`

	// IP is the host address a route into the namespace listens on, every one if empty. A route
	// out of the namespace always reaches the host's localhost.
	IP string `json:"ip,omitempty"`
}

// InternetEndpoint is public addresses, and the host's DNS resolvers.
type InternetEndpoint struct {
	// Port is the port on the internet, every port if 0.
	Port uint16 `json:"port,omitempty"`
}

// DockerEndpoint is a Docker daemon.
type DockerEndpoint struct {
	// Address is the namespace's own address on the host, where its containers publish ports.
	Address string `json:"address"`

	// Upstream is the Docker daemon, as host:port, 127.0.0.1:2375 if empty.
	Upstream string `json:"upstream,omitempty"`
}

// The kinds of endpoint, by name.
const (
	KindNamespace = "namespace"
	KindHost      = "host"
	KindInternet  = "internet"
	KindDocker    = "docker"
)

// Kind is the name of the endpoint's kind, or "" if it has none or several.
func (e Endpoint) Kind() string {
	var kinds []string

	if e.Namespace != nil {
		kinds = append(kinds, KindNamespace)
	}

	if e.Host != nil {
		kinds = append(kinds, KindHost)
	}

	if e.Internet != nil {
		kinds = append(kinds, KindInternet)
	}

	if e.Docker != nil {
		kinds = append(kinds, KindDocker)
	}

	if len(kinds) != 1 {
		return ""
	}

	return kinds[0]
}

// String writes the endpoint as the command line does: kind[:options].
func (e Endpoint) String() string {
	switch {
	case e.Namespace != nil:
		return withPort(KindNamespace, "", e.Namespace.Port)
	case e.Host != nil:
		return withPort(KindHost, e.Host.IP, e.Host.Port)
	case e.Internet != nil:
		return withPort(KindInternet, "", e.Internet.Port)
	case e.Docker != nil:
		return KindDocker + ":" + e.Docker.Address
	default:
		return "?"
	}
}

func withPort(kind, ip string, port uint16) string {
	parts := []string{kind}

	if ip != "" {
		parts = append(parts, ip)
	}

	if port != 0 || ip != "" {
		parts = append(parts, strconv.Itoa(int(port)))
	}

	return strings.Join(parts, ":")
}

func parsePort(s string) (uint16, error) {
	port, err := strconv.ParseUint(s, 10, 16)
	if err != nil {
		return 0, fmt.Errorf("%q isn't a port", s)
	}

	return uint16(port), nil
}
