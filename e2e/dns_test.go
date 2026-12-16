//go:build linux

package e2e

import (
	"net"
	"os"
	"path/filepath"
	"testing"
)

// TestLoopbackResolver checks that names resolve inside with a route to the internet when the
// host's resolver is on a loopback address, as systemd-resolved's is, though inside that address is
// the namespace's own.
func TestLoopbackResolver(t *testing.T) {
	c := newCLI(t)
	needs(t, "python3")

	udp, err := net.ListenPacket("udp", "127.0.0.153:53")
	if err != nil {
		t.Skipf("can't serve DNS on the host's loopback: %v", err)
	}

	echoUDP(t, udp)

	tcp, err := net.Listen("tcp", "127.0.0.153:53")
	if err != nil {
		t.Skipf("can't serve DNS on the host's loopback: %v", err)
	}

	echoTCP(t, tcp)

	resolvConf := filepath.Join(t.TempDir(), "resolv.conf")
	if err := os.WriteFile(resolvConf, []byte("nameserver 127.0.0.153\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	c.env = append(c.env, "NETWORK_NAMESPACE_RESOLV_CONF="+resolvConf)
	answered := map[string]string{"udp": "udp-query", "tcp": "tcp-query"}
	refused := map[string]string{
		"udp": "error: TimeoutError",
		"tcp": "error: ConnectionRefusedError",
	}

	tests := []struct {
		name   string
		routes []string
		want   map[string]string
	}{
		{"to-the-internet", []string{"to-internet"}, answered},
		{
			"to-the-internet-on-443-only",
			[]string{"to-internet --external-port 443", "to-host"},
			answered,
		},
		{"to-the-host-only", []string{"to-host"}, refused},
		{"nowhere", nil, refused},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			c := c.with(t)
			c.namespace(test.name, test.routes...)

			out, code := c.run("exec", test.name, "--", "python3", "-c", query)
			if code != 0 {
				t.Fatalf("exec exited %d", code)
			}

			got := results(out)
			for key, value := range test.want {
				if got[key] != value {
					t.Errorf("%s = %q, want %q", key, got[key], value)
				}
			}
		})
	}
}

// TestBlockedDomains checks that DNS queries for a blocked name, or a name under it, get NXDOMAIN
// from the namespace, while other names, a lookalike among them, go on to the resolver.
func TestBlockedDomains(t *testing.T) {
	c := newCLI(t)
	needs(t, "python3")

	udp, err := net.ListenPacket("udp", "127.0.0.154:53")
	if err != nil {
		t.Skipf("can't serve DNS on the host's loopback: %v", err)
	}

	echoUDP(t, udp)

	resolvConf := filepath.Join(t.TempDir(), "resolv.conf")
	if err := os.WriteFile(resolvConf, []byte("nameserver 127.0.0.154\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	c.env = append(c.env, "NETWORK_NAMESPACE_RESOLV_CONF="+resolvConf)
	c.namespace("dns", "to-internet --blocked-domain blocked.test")

	out, code := c.run("exec", "dns", "--", "python3", "-c", lookup,
		"blocked.test", "API.Blocked.Test", "allowed.test", "notblocked.test")
	if code != 0 {
		t.Fatalf("exec exited %d", code)
	}

	want := map[string]string{
		"blocked.test":     "rcode-3",
		"API.Blocked.Test": "rcode-3",
		"allowed.test":     "forwarded",
		"notblocked.test":  "forwarded",
	}

	got := results(out)
	for name, result := range want {
		if got[name] != result {
			t.Errorf("%s: %q, want %q", name, got[name], result)
		}
	}
}
