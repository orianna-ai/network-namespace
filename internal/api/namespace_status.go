package api

// NamespaceStatus is what a running namespace is.
type NamespaceStatus struct {
	// PID is the pid of the namespace's helper, which every command inside descends from.
	PID int `json:"pid"`

	// IP is the namespace's IPv4 address on its link to the gateway.
	IP string `json:"ip"`

	// GatewayIP is the gateway's IPv4 address, which commands inside reach the host at.
	GatewayIP string `json:"gateway_ip"`

	// Dir is the namespace's folder on the host, which holds its sockets, its lock and its log.
	Dir string `json:"dir"`

	// Routes are the routes the namespace runs for each of its routes, by name, with every value
	// filled in, including those it picked. Each route runs one, except a from_host route for
	// every port, which runs one per port listening inside, sorted by that port.
	Routes map[string][]Route `json:"routes"`

	// ListeningPorts are the TCP ports listening inside, on any address, sorted: those commands
	// inside listen on, and those the namespace's containers publish, which reach localhost inside,
	// but not the port of the route to Docker's API. They're TCP only: a UDP socket is never
	// listed.
	ListeningPorts []uint16 `json:"listening_ports"`
}
