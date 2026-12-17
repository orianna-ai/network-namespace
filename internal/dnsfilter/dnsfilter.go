// Package dnsfilter answers DNS queries about blocked names itself, with NXDOMAIN, so that they're
// never forwarded.
package dnsfilter

import (
	"strings"

	"golang.org/x/net/dns/dnsmessage"
)

// Port is the port DNS queries go to.
const Port = 53

// Normalize is `name` as names are compared: in lower case, without a trailing dot.
func Normalize(name string) string {
	return strings.TrimSuffix(strings.ToLower(name), ".")
}

// blocked reports whether `name` is one of `domains`, or a name under one: example.com blocks
// itself and api.example.com, but not notexample.com. `domains` are normalized. It builds no
// string for each domain, as it runs on every DNS query.
func blocked(name string, domains []string) bool {
	name = Normalize(name)

	for _, domain := range domains {
		rest, ok := strings.CutSuffix(name, domain)
		if ok && (rest == "" || strings.HasSuffix(rest, ".")) {
			return true
		}
	}

	return false
}

// Reply is an NXDOMAIN answer to `query`, a DNS message, if it asks about a name in `domains`, or
// under one, whatever the type of the question. It's nil for any other message.
func Reply(query []byte, domains []string) []byte {
	var parser dnsmessage.Parser

	header, err := parser.Start(query)
	if err != nil || header.Response {
		return nil
	}

	question, err := parser.Question()
	if err != nil || !blocked(question.Name.String(), domains) {
		return nil
	}

	answer := dnsmessage.Message{
		ID:                 header.ID,
		Response:           true,
		OpCode:             header.OpCode,
		RecursionDesired:   header.RecursionDesired,
		RecursionAvailable: true,
		RCode:              dnsmessage.RCodeNameError,
		Questions:          []dnsmessage.Question{question},
	}

	reply, err := answer.Pack()
	if err != nil {
		return nil
	}

	return reply
}
