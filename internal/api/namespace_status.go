package api

// NamespaceStatus is what a running namespace is.
type NamespaceStatus struct {
	// PID is the pid of the namespace's helper, which every command inside descends from.
	PID int `json:"pid"`

	// Address is the namespace's address on its link to the gateway.
	Address string `json:"address"`

	// Gateway is the address commands inside reach the host at.
	Gateway string `json:"gateway"`

	// Routes are the spec's routes as they are, with the host ports routes into the namespace
	// listen on.
	Routes []Route `json:"routes"`

	// Dir is the namespace's folder on the host, which holds its sockets, its lock and its log.
	Dir string `json:"dir"`

	// ListeningPorts are the ports listening on localhost inside: those commands inside listen on,
	// and those the namespace's containers publish.
	ListeningPorts []uint16 `json:"listening_ports"`
}
