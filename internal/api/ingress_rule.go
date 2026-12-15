package api

// IngressRule carries external ports to internal ports on localhost inside.
type IngressRule struct {
	// Ports are the external ports to listen on, and the internal ports they reach.
	Ports []Port `json:"ports"`
}

// ParseIngressRule parses an ingress rule for one port,
// [[external_ip:]external_port:]internal_port.
func ParseIngressRule(s string) (IngressRule, error) {
	port, err := ParsePort(s)
	if err != nil {
		return IngressRule{}, err
	}

	return IngressRule{Ports: []Port{port}}, nil
}
