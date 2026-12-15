package api

// EgressRule allows commands inside to reach a destination.
type EgressRule struct {
	// To is "internet", public addresses and the host's DNS resolvers, or "host", the host's
	// localhost.
	To string `json:"to"`
}

// The destinations egress rules can allow.
const (
	Internet = "internet"
	Host     = "host"
)
