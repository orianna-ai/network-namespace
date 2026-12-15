package cmd

import (
	"os"

	"github.com/orianna-ai/network-namespace/internal/control"
	"github.com/orianna-ai/network-namespace/internal/server"
)

// backend serves a server's API.
type backend struct {
	*server.Server
}

func (b backend) Exec(command, env []string, dir string, stdio [3]*os.File) (control.Process, error) {
	return b.Server.Exec(command, env, dir, stdio)
}

func (b backend) Delete() {
	b.Close()
}
