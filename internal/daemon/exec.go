//go:build linux

package daemon

import (
	"os"

	"github.com/orianna-ai/network-namespace/internal/api"
	"github.com/orianna-ai/network-namespace/internal/netns"
)

// Exec starts `command` inside, in `dir`, on `stdio`, with the environment env makes of `env`.
func (d *Daemon) Exec(
	command, env []string,
	dir string,
	stdio [3]*os.File,
) (*netns.Process, error) {
	d.mu.Lock()
	dockerPort := d.dockerRoute.InternalPort
	d.mu.Unlock()

	return d.ns.Exec(command, api.CommandEnv(env, d.name, dockerPort), dir, stdio)
}
