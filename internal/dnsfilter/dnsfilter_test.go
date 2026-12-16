package dnsfilter

import (
	"testing"

	"golang.org/x/net/dns/dnsmessage"
)

func TestBlocked(t *testing.T) {
	domains := []string{"example.com"}

	tests := []struct {
		name    string
		query   string
		blocked bool
	}{
		{"the name itself", "example.com", true},
		{"a subdomain", "api.example.com", true},
		{"a deeper subdomain", "a.b.example.com", true},
		{"a lookalike", "notexample.com", false},
		{"a parent", "com", false},
		{"another case", "API.Example.COM", true},
		{"a trailing dot", "example.com.", true},
		{"another name", "example.org", false},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := Blocked(test.query, domains); got != test.blocked {
				t.Errorf("Blocked(%q) = %v, want %v", test.query, got, test.blocked)
			}
		})
	}
}

func TestReply(t *testing.T) {
	domains := []string{"example.com"}

	tests := []struct {
		name     string
		query    string
		kind     dnsmessage.Type
		response bool
		answered bool
	}{
		{"a blocked name", "api.example.com.", dnsmessage.TypeA, false, true},
		{"another type", "example.com.", dnsmessage.TypeAAAA, false, true},
		{"an allowed name", "example.org.", dnsmessage.TypeA, false, false},
		{"a response", "example.com.", dnsmessage.TypeA, true, false},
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
