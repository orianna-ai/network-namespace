package cmd

import (
	"testing"

	"github.com/orianna-ai/network-namespace/internal/control"
)

func TestParseIngress(t *testing.T) {
	tests := []struct {
		spec string
		want control.IngressRequest
		err  bool
	}{
		{spec: "3000", want: control.IngressRequest{HostPort: 3000, Port: 3000}},
		{spec: "0:3000", want: control.IngressRequest{Port: 3000}},
		{spec: "127.0.0.1:32001:3000", want: control.IngressRequest{HostAddress: "127.0.0.1", HostPort: 32001, Port: 3000}},
		{spec: "32001:0", err: true},
		{spec: "a:b:c:d", err: true},
		{spec: "web", err: true},
	}

	for _, test := range tests {
		got, err := parseIngress(test.spec)
		if (err != nil) != test.err || got != test.want {
			t.Errorf("parseIngress(%q) = %+v, %v; want %+v, error %v", test.spec, got, err, test.want, test.err)
		}
	}
}
