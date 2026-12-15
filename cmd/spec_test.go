package cmd

import (
	"testing"

	"github.com/orianna-ai/network-namespace/internal/api"
)

func TestParseIngress(t *testing.T) {
	tests := []struct {
		s    string
		want api.IngressRule
		err  bool
	}{
		{s: "3000", want: api.IngressRule{HostPort: 3000, Port: 3000}},
		{s: "0:3000", want: api.IngressRule{Port: 3000}},
		{s: "127.0.0.1:32001:3000", want: api.IngressRule{HostAddress: "127.0.0.1", HostPort: 32001, Port: 3000}},
		{s: "32001:0", err: true},
		{s: "a:b:c:d", err: true},
		{s: "web", err: true},
	}

	for _, test := range tests {
		got, err := parseIngress(test.s)
		if (err != nil) != test.err || got != test.want {
			t.Errorf("parseIngress(%q) = %+v, %v; want %+v, error %v", test.s, got, err, test.want, test.err)
		}
	}
}
