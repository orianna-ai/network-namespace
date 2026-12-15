package cmd

import "testing"

func TestParseForward(t *testing.T) {
	for _, test := range []struct {
		spec string
		want forwardSpec
		err  bool
	}{
		{spec: "3000", want: forwardSpec{hostPort: 3000, port: 3000}},
		{spec: "32000:3000", want: forwardSpec{hostPort: 32000, port: 3000}},
		{spec: "127.0.0.1:0:3000", want: forwardSpec{hostAddress: "127.0.0.1", port: 3000}},
		{spec: "x:3000", err: true},
		{spec: "a:1:2:3", err: true},
	} {
		got, err := parseForward(test.spec)
		if (err != nil) != test.err || (err == nil && got != test.want) {
			t.Errorf("parseForward(%q) = %+v, %v", test.spec, got, err)
		}
	}
}

func TestParseReverse(t *testing.T) {
	for _, test := range []struct {
		spec string
		want reverseSpec
		err  bool
	}{
		{spec: "12321", want: reverseSpec{port: 12321, hostPort: 12321}},
		{spec: "5432:15432", want: reverseSpec{port: 5432, hostPort: 15432}},
		{spec: "0", err: true},
		{spec: "1:2:3", err: true},
	} {
		got, err := parseReverse(test.spec)
		if (err != nil) != test.err || (err == nil && got != test.want) {
			t.Errorf("parseReverse(%q) = %+v, %v", test.spec, got, err)
		}
	}
}
