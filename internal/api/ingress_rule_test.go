package api

import "testing"

func TestParseIngressRule(t *testing.T) {
	tests := []struct {
		s    string
		want IngressRule
		err  bool
	}{
		{s: "3000", want: IngressRule{HostPort: 3000, Port: 3000}},
		{s: "0:3000", want: IngressRule{Port: 3000}},
		{s: "127.0.0.1:32001:3000", want: IngressRule{HostAddress: "127.0.0.1", HostPort: 32001, Port: 3000}},
		{s: "32001:0", err: true},
		{s: "a:b:c:d", err: true},
		{s: "web", err: true},
	}

	for _, test := range tests {
		got, err := ParseIngressRule(test.s)
		if (err != nil) != test.err || got != test.want {
			t.Errorf("ParseIngressRule(%q) = %+v, %v; want %+v, error %v", test.s, got, err, test.want, test.err)
		}
	}
}
