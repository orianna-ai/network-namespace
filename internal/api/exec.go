package api

// ExecRequest starts a command; it carries the command's stdin, stdout and stderr.
type ExecRequest struct {
	Command []string `json:"command"`
	Env     []string `json:"env"`
	Dir     string   `json:"dir"`
}

// ExecMessage is the rest of an exec: the server says the command started or why not, then how it
// exited; the client sends signals for it.
type ExecMessage struct {
	Error    string `json:"error,omitempty"`
	Started  bool   `json:"started,omitempty"`
	Signal   int    `json:"signal,omitempty"`
	ExitCode *int   `json:"exit_code,omitempty"`
}
