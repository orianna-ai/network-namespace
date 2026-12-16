//go:build linux

package e2e

import (
	"strings"
	"testing"
	"time"
)

// bind is a Python script that, after half a second, binds a socket for each argument, as tcp:PORT
// (listening) or udp:PORT, on 127.0.0.1, and holds them.
const bind = `
import socket, sys, time
time.sleep(0.5)
held = []
for arg in sys.argv[1:]:
    kind, port = arg.split(":")
    s = socket.socket(socket.AF_INET, socket.SOCK_STREAM if kind == "tcp" else socket.SOCK_DGRAM)
    s.bind(("127.0.0.1", int(port)))
    if kind == "tcp":
        s.listen()
    held.append(s)
time.sleep(300)
`

// TestWait checks that wait exits 0 once every port it's given listens over TCP, 1 if its timeout
// passes first, naming the ports that don't, and 125 if its flags are wrong.
func TestWait(t *testing.T) {
	c := newCLI(t)
	needs(t, "python3")

	tests := []struct {
		name    string
		sockets []string
		args    []string
		code    int
		stderr  string
	}{
		{
			name:    "a port that listens later",
			sockets: []string{"tcp:3000"},
			args:    []string{"--listening-tcp-port", "3000"},
		},
		{
			name:    "two ports, one given twice",
			sockets: []string{"tcp:3000", "tcp:4000"},
			args: []string{
				"--listening-tcp-port", "4000",
				"--listening-tcp-port", "3000",
				"--listening-tcp-port", "4000",
			},
		},
		{
			name:   "a port that never listens",
			args:   []string{"--listening-tcp-port", "3000", "--timeout", "500ms"},
			code:   1,
			stderr: "isn't listening on TCP port 3000: timed out after 500ms",
		},
		{
			name:    "some of the ports",
			sockets: []string{"tcp:3000"},
			args: []string{
				"--listening-tcp-port", "3000",
				"--listening-tcp-port", "4000",
				"--listening-tcp-port", "5000",
				"--timeout", "2s",
			},
			code:   1,
			stderr: "isn't listening on TCP ports 4000, 5000: timed out after 2s",
		},
		{
			name:    "a UDP port",
			sockets: []string{"udp:3000"},
			args:    []string{"--listening-tcp-port", "3000", "--timeout", "2s"},
			code:    1,
			stderr:  "isn't listening on TCP port 3000",
		},
		{name: "no condition", code: 125, stderr: "give a condition to wait for"},
		{
			name:   "the old --port flag",
			args:   []string{"--port", "3000"},
			code:   125,
			stderr: "unknown flag: --port",
		},
		{
			name:   "port 0",
			args:   []string{"--listening-tcp-port", "0"},
			code:   125,
			stderr: `--listening-tcp-port "0" isn't a port`,
		},
		{
			name:   "a port too large",
			args:   []string{"--listening-tcp-port", "65536"},
			code:   125,
			stderr: `--listening-tcp-port "65536" isn't a port`,
		},
		{
			name:   "a timeout of 0",
			args:   []string{"--listening-tcp-port", "3000", "--timeout", "0s"},
			code:   125,
			stderr: "--timeout 0s isn't positive",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			c := c.with(t)
			c.namespace("wait")

			if test.sockets != nil {
				c.start(append([]string{"exec", "wait", "--", "python3", "-c", bind},
					test.sockets...)...)
			}

			out, stderr, code := c.runWithStderr(append([]string{"wait", "wait"}, test.args...)...)
			if code != test.code || out != "" || !strings.Contains(stderr, test.stderr) {
				t.Errorf("wait exited %d with stdout %q and stderr %q, want %d and %q",
					code, out, stderr, test.code, test.stderr)
			}

			_ = c.command("delete", "wait").Run()
		})
	}
}

// TestWaitNotRunning checks that wait fails at once, rather than at its timeout, when the
// namespace isn't running or ends while it waits.
func TestWaitNotRunning(t *testing.T) {
	c := newCLI(t)

	tests := []struct {
		name   string
		create bool
		stderr string
	}{
		{"a namespace that isn't running", false, "missing: no namespace of that name is running"},
		{"a namespace deleted while waiting", true, "ended while waiting for TCP port 3000"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			c := c.with(t)

			if test.create {
				c.namespace("missing")
				time.AfterFunc(time.Second, func() { _ = c.command("delete", "missing").Run() })
			}

			start := time.Now()

			_, stderr, code := c.runWithStderr("wait", "missing", "--listening-tcp-port", "3000",
				"--timeout", "1m")
			if code != 125 || !strings.Contains(stderr, test.stderr) {
				t.Errorf("wait exited %d with %q, want 125 and %q", code, stderr, test.stderr)
			}

			if elapsed := time.Since(start); elapsed > 10*time.Second {
				t.Errorf("wait took %s to fail", elapsed)
			}
		})
	}
}
