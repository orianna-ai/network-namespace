//go:build linux

package e2e

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// TestPort checks that port prints the address that reaches a port across each kind of route, and
// that the address it prints works: the host reaches the server inside at a from-host address,
// and commands inside reach the host's server at a to-host address. It also checks the listing,
// --json, and the errors and exit codes when no route maps the port.
func TestPort(t *testing.T) {
	c := newCLI(t)
	needs(t, "python3", "curl")

	published := strconv.Itoa(freePort(t))
	hostPort := listenOnHost(t, "host")
	host := strconv.Itoa(hostPort)
	fromHost := "from-host --internal-port 3000 --external-port " + published
	toHost := "to-host --internal-port 15432 --external-port " + host

	exact := func(s string) string { return "^" + regexp.QuoteMeta(s) + "$" }

	tests := []struct {
		name   string
		routes []string
		serve  []string
		bind   []string
		args   []string
		stdout string
		dial   string
		code   int
		stderr string
	}{
		{
			name:   "from-host for a port",
			routes: []string{fromHost},
			serve:  []string{"3000"},
			args:   []string{"from-host", "3000"},
			stdout: exact("127.0.0.1:" + published + "\n"),
			dial:   "from the host",
		},
		{
			name:   "from-host for every port, once the port listens",
			routes: []string{"from-host"},
			serve:  []string{"3000@1"},
			args:   []string{"from-host", "3000/tcp", "--timeout", "10s"},
			stdout: `^127\.0\.0\.1:\d+\n$`,
			dial:   "from the host",
		},
		{
			name:   "to-host for a remapped port",
			routes: []string{toHost},
			args:   []string{"to-host", host},
			stdout: exact("127.0.0.1:15432\n"),
			dial:   "from inside",
		},
		{
			name:   "to-host for a port not remapped",
			routes: []string{"to-host --internal-port " + host},
			args:   []string{"to-host", host + "/tcp"},
			stdout: exact("127.0.0.1:" + host + "\n"),
			dial:   "from inside",
		},
		{
			name:   "to-host for every port",
			routes: []string{"to-host"},
			args:   []string{"to-host", host},
			stdout: exact("127.0.0.1:" + host + "\n"),
			dial:   "from inside",
		},
		{
			name:   "to-host for a port a command inside listens on too",
			routes: []string{"to-host"},
			bind:   []string{"tcp:" + host},
			args:   []string{"to-host", host},
			stdout: exact("192.168.127.1:" + host + "\n"),
			dial:   "from inside",
		},
		{
			name: "to-host for the port of the Docker API",
			routes: []string{
				"to-docker --docker-host tcp://127.0.0.1:1",
				"to-host --internal-port 2375 --external-port " + host,
			},
			args:   []string{"to-host", host},
			stdout: exact("192.168.127.1:2375\n"),
			dial:   "from inside",
		},
		{
			name:   "every mapping",
			routes: []string{fromHost, toHost, "to-internet"},
			stdout: exact(fmt.Sprintf("from-host 3000/tcp -> 127.0.0.1:%s\n"+
				"to-host %s/tcp <- 127.0.0.1:15432\n", published, host)),
		},
		{
			name:   "every mapping as JSON",
			routes: []string{fromHost, toHost},
			args:   []string{"--json"},
			stdout: exact(fmt.Sprintf(`[
  {
    "kind": "from-host",
    "port": 3000,
    "protocol": "tcp",
    "address": "127.0.0.1:%s"
  },
  {
    "kind": "to-host",
    "port": %s,
    "protocol": "tcp",
    "address": "127.0.0.1:15432"
  }
]
`, published, host)),
		},
		{name: "no mappings as JSON", args: []string{"--json"}, stdout: exact("[]\n")},
		{
			name:   "one port as JSON",
			routes: []string{toHost},
			args:   []string{"to-host", host, "--json"},
			stdout: exact(fmt.Sprintf(`[
  {
    "kind": "to-host",
    "port": %s,
    "protocol": "tcp",
    "address": "127.0.0.1:15432"
  }
]
`, host)),
		},
		{
			name:   "no from-host route",
			routes: []string{toHost},
			args:   []string{"from-host", "3000"},
			code:   125,
			stderr: `no from-host route maps port 3000 inside port: add one with ` +
				`"network-namespace route port from-host --internal-port 3000"`,
		},
		{
			name:   "every port, before the port listens",
			routes: []string{"from-host"},
			args:   []string{"from-host", "3000"},
			code:   125,
			stderr: "nothing listens on port 3000 inside port yet",
		},
		{
			name:   "every port, when the port never listens",
			routes: []string{"from-host"},
			args:   []string{"from-host", "3000", "--timeout", "500ms"},
			code:   1,
			stderr: "isn't listening on TCP port 3000: timed out after 500ms",
		},
		{
			name:   "no to-host route",
			routes: []string{fromHost},
			args:   []string{"to-host", host},
			code:   125,
			stderr: "no to-host route reaches host port " + host + " from port: add one with " +
				`"network-namespace route port to-host --internal-port ` + host + `"`,
		},
		{
			name:   "a UDP port",
			args:   []string{"from-host", "53/udp"},
			code:   125,
			stderr: `"53/udp": routes carry TCP only`,
		},
		{
			name:   "to-host with --timeout",
			routes: []string{toHost},
			args:   []string{"to-host", host, "--timeout", "5s"},
			code:   125,
			stderr: "--timeout waits for from-host PORT alone",
		},
		{
			name:   "a kind port doesn't answer for",
			args:   []string{"to-internet", "443"},
			code:   125,
			stderr: `"to-internet" isn't a kind port answers for`,
		},
		{
			name:   "a kind without a port",
			args:   []string{"from-host"},
			code:   125,
			stderr: "give KIND and PORT together",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			c := c.with(t)
			c.namespace("port", test.routes...)

			if test.serve != nil {
				c.start(append([]string{"exec", "port", "--", "python3", "-c", boot, "inside"},
					test.serve...)...)
			}

			if test.bind != nil {
				c.start(append([]string{"exec", "port", "--", "python3", "-c", bind},
					test.bind...)...)
				waitListening(t, c, "port", hostPort)
			}

			out, stderr, code := c.runWithStderr(append([]string{"port", "port"}, test.args...)...)
			if code != test.code || !regexp.MustCompile(test.stdout).MatchString(out) ||
				!strings.Contains(stderr, test.stderr) {
				t.Fatalf("port exited %d with stdout %q and stderr %q, want %d, %q and %q",
					code, out, stderr, test.code, test.stdout, test.stderr)
			}

			for address := range strings.Lines(out) {
				dialPort(t, c, test.dial, strings.TrimSpace(address))
			}
		})
	}
}

// dialPort checks that `address`, as port printed it, reaches the server on the other side when
// dialed `from` the host or from inside the namespace port. It checks nothing if `from` is empty.
func dialPort(t *testing.T, c cli, from, address string) {
	t.Helper()

	switch from {
	case "from the host":
		waitFor(t, "http://"+address, "inside")
	case "from inside":
		ip, port, _ := strings.Cut(address, ":")

		got, _ := c.run("exec", "port", "--", "python3", "-c", printReply, ip, port)
		if strings.TrimSpace(got) != "host" {
			t.Errorf("%s answered %q from inside, want the host's server", address, got)
		}
	}
}
