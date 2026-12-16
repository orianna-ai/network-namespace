package api

// ExecRequest starts a command. The client sends it first, with the command's stdin, stdout and
// stderr.
type ExecRequest struct {
	// Command is the command and its arguments.
	Command []string `json:"command"`

	// Env is the command's environment.
	Env []string `json:"env"`

	// Dir is the command's working directory.
	Dir string `json:"dir"`
}
