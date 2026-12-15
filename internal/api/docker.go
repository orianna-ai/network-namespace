package api

// Docker serves DOCKER_HOST inside.
type Docker struct {
	// Address is the namespace's own address on the host, where its containers publish ports.
	Address string `json:"address"`

	// Upstream is the Docker daemon, 127.0.0.1:2375 if empty.
	Upstream string `json:"upstream,omitempty"`
}
