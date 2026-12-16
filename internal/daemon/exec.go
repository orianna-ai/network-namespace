//go:build linux

package daemon

import (
	"cmp"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"

	"github.com/orianna-ai/network-namespace/internal/api"
	"github.com/orianna-ai/network-namespace/internal/netns"
)

// Exec starts `command` inside, with `env` naming the namespace, in `dir`, on `stdio`.
func (d *Daemon) Exec(
	command, env []string,
	dir string,
	stdio [3]*os.File,
) (*netns.Process, error) {
	d.mu.Lock()
	dockerPort := d.dockerRoute.InternalPort
	d.mu.Unlock()

	return d.ns.Exec(command, d.env(env, dockerPort), dir, stdio)
}

// env is a command's environment inside: `env`, naming the namespace, with DOCKER_HOST served
// inside on `dockerPort` with a route to Docker, or moved from the host's loopback to the gateway
// without, on Docker's port 2375 if it names none.
func (d *Daemon) env(env []string, dockerPort uint16) []string {
	env = setEnv(env, "NETWORK_NAMESPACE", d.name)

	if dockerPort != 0 {
		return setEnv(env, "DOCKER_HOST", fmt.Sprintf("tcp://127.0.0.1:%d", dockerPort))
	}

	for _, kv := range env {
		dockerHost, ok := strings.CutPrefix(kv, "DOCKER_HOST=")
		if !ok {
			continue
		}

		if u, err := url.Parse(dockerHost); err == nil && u.Scheme == "tcp" {
			if ip, err := netip.ParseAddr(u.Hostname()); (err == nil && ip.IsLoopback()) ||
				u.Hostname() == "localhost" {
				port := cmp.Or(u.Port(), strconv.Itoa(api.DefaultDockerInternalPort))
				u.Host = net.JoinHostPort(d.gateway.String(), port)
				env = setEnv(env, "DOCKER_HOST", u.String())
			}
		}
	}

	return env
}

// setEnv is `env` with `key` set to `value`, in place of any value it had.
func setEnv(env []string, key, value string) []string {
	result := slices.DeleteFunc(
		slices.Clone(env),
		func(kv string) bool { return strings.HasPrefix(kv, key+"=") },
	)

	return append(result, key+"="+value)
}
