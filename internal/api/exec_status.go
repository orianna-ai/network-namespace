package api

// ExecStatus is what the server tells the client about an exec's command: first that it started or
// why it didn't, then, once it has started, how it exited.
type ExecStatus struct {
	// Started says the command started.
	Started bool `json:"started,omitempty"`

	// Error is why the command didn't start.
	Error string `json:"error,omitempty"`

	// ExitCode is the command's exit code, or, with Error, the code exec exits with: 127 if the
	// command wasn't found, 126 if it couldn't be run, and 125 otherwise.
	ExitCode *int `json:"exit_code,omitempty"`
}
