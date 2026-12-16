package api

import (
	"fmt"
	"slices"
	"strings"
)

// CommandEnv is a command's environment in the namespace `name`: `env` with NETWORK_NAMESPACE set
// to `name`, and with a route to Docker, DOCKER_HOST served inside on `dockerPort`.
func CommandEnv(env []string, name string, dockerPort uint16) []string {
	env = setEnv(env, "NETWORK_NAMESPACE", name)

	if dockerPort == 0 {
		return env
	}

	return setEnv(env, "DOCKER_HOST", fmt.Sprintf("tcp://127.0.0.1:%d", dockerPort))
}

// setEnv is `env` with `key` set to `value`, in place of any value it had.
func setEnv(env []string, key, value string) []string {
	result := slices.DeleteFunc(
		slices.Clone(env),
		func(kv string) bool { return strings.HasPrefix(kv, key+"=") },
	)

	return append(result, key+"="+value)
}
