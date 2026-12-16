//go:build linux

package daemon

import (
	"fmt"
	"os"
	"slices"
	"strings"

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

	return d.ns.Exec(command, d.env(env, dockerPort), dir, stdio)
}

// env is a command's environment inside: `env` with NETWORK_NAMESPACE set to the namespace's
// name, and with a route to Docker, DOCKER_HOST served inside on `dockerPort`, and
// COMPOSE_PROJECT_NAME the namespace's, unless `env` sets it.
func (d *Daemon) env(env []string, dockerPort uint16) []string {
	env = setEnv(env, "NETWORK_NAMESPACE", d.name)

	if dockerPort == 0 {
		return env
	}

	if !slices.ContainsFunc(env, isComposeProjectName) {
		env = setEnv(env, "COMPOSE_PROJECT_NAME", composeProjectName(d.name))
	}

	return setEnv(env, "DOCKER_HOST", fmt.Sprintf("tcp://127.0.0.1:%d", dockerPort))
}

// isComposeProjectName reports whether `kv` sets COMPOSE_PROJECT_NAME.
func isComposeProjectName(kv string) bool {
	return strings.HasPrefix(kv, "COMPOSE_PROJECT_NAME=")
}

// composeProjectName is the Compose project name of the namespace `name`: its name in lower case,
// with dots as dashes, as Compose allows only lower case letters, digits, dashes and underscores.
// Compose names a project after its directory otherwise, so two namespaces of one repository
// would share their containers.
func composeProjectName(name string) string {
	return strings.ReplaceAll(strings.ToLower(name), ".", "-")
}

// setEnv is `env` with `key` set to `value`, in place of any value it had.
func setEnv(env []string, key, value string) []string {
	result := slices.DeleteFunc(
		slices.Clone(env),
		func(kv string) bool { return strings.HasPrefix(kv, key+"=") },
	)

	return append(result, key+"="+value)
}
