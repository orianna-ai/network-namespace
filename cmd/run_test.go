package cmd

import "testing"

func TestParsePublish(t *testing.T) {
	for _, test := range []struct {
		spec string
		want publishSpec
		err  bool
	}{
		{spec: "3000", want: publishSpec{hostPort: 3000, port: 3000}},
		{spec: "32000:3000", want: publishSpec{hostPort: 32000, port: 3000}},
		{spec: "127.0.0.1:0:3000", want: publishSpec{hostAddress: "127.0.0.1", port: 3000}},
		{spec: "x:3000", err: true},
		{spec: "1:2:3:4", err: true},
	} {
		got, err := parsePublish(test.spec)
		if (err != nil) != test.err || (err == nil && got != test.want) {
			t.Errorf("parsePublish(%q) = %+v, %v", test.spec, got, err)
		}
	}
}
