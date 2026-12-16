//go:build linux

package daemon

import (
	"net/netip"
	"testing"

	"golang.org/x/net/dns/dnsmessage"

	"github.com/orianna-ai/network-namespace/internal/api"
	"github.com/orianna-ai/network-namespace/internal/firewall"
)

// TestAnswer checks that answer refuses a query on port 53 for a name a route to the internet
// blocks, with NXDOMAIN, and leaves every other datagram to go on.
func TestAnswer(t *testing.T) {
	blocking := []api.Route{{ToInternet: &api.ToInternet{BlockedDomains: []string{"example.com"}}}}

	tests := []struct {
		name        string
		routes      []api.Route
		destination string
		query       string
		nxdomain    bool
	}{
		{
			name:        "a blocked name",
			routes:      blocking,
			destination: "1.1.1.1:53",
			query:       "api.example.com.",
			nxdomain:    true,
		},
		{
			name:        "an allowed name",
			routes:      blocking,
			destination: "1.1.1.1:53",
			query:       "example.org.",
		},
		{
			name:        "another port",
			routes:      blocking,
			destination: "1.1.1.1:5353",
			query:       "api.example.com.",
		},
		{
			name:        "nothing blocked",
			destination: "1.1.1.1:53",
			query:       "api.example.com.",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			d := &Daemon{}
			d.policy.Store(&firewall.Policy{Routes: test.routes})

			reply := d.answer(netip.MustParseAddrPort(test.destination), query(t, test.query))
			if !test.nxdomain {
				if reply != nil {
					t.Errorf("answer = %x, want none", reply)
				}

				return
			}

			var message dnsmessage.Message
			if err := message.Unpack(reply); err != nil {
				t.Fatalf("answer = %x: %v", reply, err)
			}

			if message.RCode != dnsmessage.RCodeNameError {
				t.Errorf("answer's rcode = %v, want NXDOMAIN", message.RCode)
			}
		})
	}
}

// query is a DNS query for the A records of `name`.
func query(t *testing.T, name string) []byte {
	t.Helper()

	message := dnsmessage.Message{
		ID:               7,
		RecursionDesired: true,
		Questions: []dnsmessage.Question{{
			Name:  dnsmessage.MustNewName(name),
			Type:  dnsmessage.TypeA,
			Class: dnsmessage.ClassINET,
		}},
	}

	packed, err := message.Pack()
	if err != nil {
		t.Fatal(err)
	}

	return packed
}
