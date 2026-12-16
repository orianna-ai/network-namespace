package api

// ExecSignal is a signal the client got, which the server sends on to the command's process group.
type ExecSignal struct {
	// Signal is the signal's number.
	Signal int `json:"signal"`
}
