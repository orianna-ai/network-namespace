package api

// ToInternet lets commands inside reach public addresses, and the host's DNS resolvers.
type ToInternet struct {
	// ExternalPort is the only port they may reach, or every port if 0.
	ExternalPort uint16 `json:"external_port,omitempty"`
}
