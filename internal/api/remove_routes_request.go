package api

// RemoveRoutesRequest is the body of a request to remove routes from a namespace.
type RemoveRoutesRequest struct {
	// Names are the names of the routes to remove.
	Names []string `json:"names"`
}
