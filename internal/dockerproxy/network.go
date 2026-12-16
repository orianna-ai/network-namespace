//go:build linux

package dockerproxy

import (
	"fmt"
	"strings"
)

// checkNetwork refuses the network mode `mode` if it's the host's network, which has the host's
// ports, or the network of a container another namespace created, which has that namespace's.
func (p *Proxy) checkNetwork(mode string) error {
	if mode == "host" {
		return fmt.Errorf(
			"network mode %s isn't supported: it can use every port of the host, not only the "+
				"namespace's own",
			mode,
		)
	}

	id, ok := strings.CutPrefix(mode, "container:")
	if !ok {
		return nil
	}

	owner, err := p.containerOwner(id)
	if err != nil {
		return fmt.Errorf("network mode %s: %w", mode, err)
	}

	if owner != p.namespace {
		return fmt.Errorf(
			"network mode %s isn't supported: container %s wasn't created in this namespace",
			mode,
			id,
		)
	}

	return nil
}

// containerOwner is the name of the namespace that created a container, or "" if none did.
func (p *Proxy) containerOwner(id string) (string, error) {
	inspected, err := p.inspectContainer(id)

	return inspected.Labels[Label], err
}
