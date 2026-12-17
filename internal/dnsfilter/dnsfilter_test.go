package dnsfilter

import (
	"testing"

	"golang.org/x/net/dns/dnsmessage"
)

// TestBlocked checks that blocked matches a blocked domain and the names under it, in any case
// and with or without a trailing dot, and no other name.
func TestBlocked(t *testing.T) {
	domains := []string{"example.com"}

	tests := []struct {
		name    string
		query   string
		blocked bool
	}{
		{name: "the name itself", query: "example.com", blocked: true},
		{name: "a subdomain", query: "api.example.com", blocked: true},
		{name: "a deeper subdomain", query: "a.b.example.com", blocked: true},
		{name: "a lookalike", query: "notexample.com", blocked: false},
		{name: "a parent", query: "com", blocked: false},
		{name: "another case", query: "API.Example.COM", blocked: true},
		{name: "a trailing dot", query: "example.com.", blocked: true},
		{name: "another name", query: "example.org", blocked: false},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := blocked(test.query, domains); got != test.blocked {
				t.Errorf("blocked(%q) = %v, want %v", test.query, got, test.blocked)
			}
		})
	}
}

// TestReply checks that Reply answers a query about a blocked name with NXDOMAIN, whatever its
// type, and leaves other names and responses alone.
func TestReply(t *testing.T) {
	domains := []string{"example.com"}

	tests := []struct {
		name     string
		query    string
		kind     dnsmessage.Type
		response bool
		answered bool
	}{
		{
			name:     "a blocked name",
			query:    "api.example.com.",
			kind:     dnsmessage.TypeA,
			response: false,
			answered: true,
		},
		{
			name:     "another type",
			query:    "example.com.",
			kind:     dnsmessage.TypeAAAA,
			response: false,
			answered: true,
		},
		{
			name:     "an allowed name",
			query:    "example.org.",
			kind:     dnsmessage.TypeA,
			response: false,
			answered: false,
		},
		{
			name:     "a response",
			query:    "example.com.",
			kind:     dnsmessage.TypeA,
			response: true,
			answered: false,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			reply := Reply(message(t, test.query, test.kind, test.response), domains)
			if (reply != nil) != test.answered {
				t.Fatalf("answered = %v, want %v", reply != nil, test.answered)
			}

			if reply == nil {
				return
			}

			var answer dnsmessage.Message
			if err := answer.Unpack(reply); err != nil {
				t.Fatal(err)
			}

			if answer.ID != 7 || !answer.Response || answer.RCode != dnsmessage.RCodeNameError ||
				len(answer.Questions) != 1 || answer.Questions[0].Type != test.kind {
				t.Errorf("answer = %+v, want NXDOMAIN to query 7", answer)
			}
		})
	}
}

// message is a DNS message with ID 7 and one question, about `name` of type `kind`.
func message(t *testing.T, name string, kind dnsmessage.Type, response bool) []byte {
	t.Helper()

	query := dnsmessage.Message{
		ID: 7, Response: response, RecursionDesired: true,
		Questions: []dnsmessage.Question{{
			Name:  dnsmessage.MustNewName(name),
			Type:  kind,
			Class: dnsmessage.ClassINET,
		}},
	}

	packed, err := query.Pack()
	if err != nil {
		t.Fatal(err)
	}

	return packed
}
