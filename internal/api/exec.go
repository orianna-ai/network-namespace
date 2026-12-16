package api

// ExecRequest starts a command; it carries the command's stdin, stdout and stderr.
type ExecRequest struct {
	// Command is the command and its arguments.
	Command []string `json:"command"`

	// Env is the command's environment.
	Env []string `json:"env"`

	// Dir is the command's working directory.
	Dir string `json:"dir"`
}

// ExecMessage is the rest of an exec: the server says the command started or why not, then how it
// exited; the client sends signals for it.
type ExecMessage struct {
	// Error is why the command didn't start.
	Error string `json:"error,omitempty"`

	// Started says the command started.
	Started bool `json:"started,omitempty"`

	// Signal is a signal for the command.
	Signal int `json:"signal,omitempty"`

	// ExitCode is the command's exit code, or, with Error, the code exec exits with: 127 if the
	// command wasn't found, 126 if it couldn't be run, and 125 otherwise.
	ExitCode *int `json:"exit_code,omitempty"`
}
