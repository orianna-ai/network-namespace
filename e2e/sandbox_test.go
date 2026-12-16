//go:build linux

package e2e

import (
	"fmt"
	"testing"
)

// TestManyBootsInOneSandbox runs the sequence for several stacks in one sandbox, one per phone:
// boot each on the same ports, find the ports it opened, one of them late, and expose each stack
// on a loopback address of its own at the same port numbers, where a device host's forward reaches
// it.
func TestManyBootsInOneSandbox(t *testing.T) {
	c := newCLI(t)
	needs(t, "python3")

	stackPorts := []int{3000, 8081, 9999}

	for i, name := range []string{"phone-1", "phone-2", "phone-3"} {
		c.namespace(name)
		c.start("exec", name, "--", "python3", "-c", boot, name, "3000", "8081", "9999@1")

		waitListening(t, c, name, stackPorts...)

		ip := fmt.Sprintf("127.0.0.%d", 11+i)
		for _, port := range stackPorts {
			route := fmt.Sprintf("from-host --internal-port %d --external-port %d --external-ip %s",
				port, port, ip)
			if _, code := c.route(name, route); code != 0 {
				t.Fatalf("%s: route %s failed", name, route)
			}
		}

		for _, port := range stackPorts {
			waitFor(t, fmt.Sprintf("http://%s:%d", ip, port), name)
		}
	}
}
