package api

// Status is what a running namespace is.
type Status struct {
	// Pid is the namespace's pid 1, in the host's pid namespace.
	Pid int `json:"pid"`

	// Address is the namespace's address, and Gateway the address that reaches the host.
	Address string `json:"address"`
	Gateway string `json:"gateway"`

	// IngressRules are the spec's ingress rules as they listen, with the host ports they were given.
	IngressRules []IngressRule `json:"ingress_rules"`

	// ListeningPorts are the ports commands inside listen on.
	ListeningPorts []uint16 `json:"listening_ports"`
}
