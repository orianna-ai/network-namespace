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

	// Routes are the routes each of the spec's routes runs, by its name, each with every value
	// filled in, including those the namespace picked: a from_host route's host address and port, a
	// to_docker route's Docker daemon, port and external IP, a to_internet route's every blocked
	// range, a to_host route's host port. Each route runs one route, but a from_host route for
	// every port, which runs one from_host route for each port it forwards, sorted by the port
	// inside, and none while nothing listens. Read as a route, each runs the same.
	Routes map[string][]Route `json:"routes"`

	// ListeningPorts are the TCP ports listening inside, on any address, sorted: those commands
	// inside listen on, and those the namespace's containers publish, which reach localhost inside,
	// but not the port of the route to Docker's API. They're TCP only: a UDP socket is never
	// listed.
	ListeningPorts []uint16 `json:"listening_ports"`
}
