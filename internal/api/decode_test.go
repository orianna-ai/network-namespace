package api

import (
	"errors"
	"io"
	"strings"
	"testing"
	"testing/iotest"
)

// TestDecode checks that Decode reads a namespace's spec.
func TestDecode(t *testing.T) {
	var spec NamespaceSpec

	err := Decode(strings.NewReader(`{"routes": {"web": {"to_internet": {}}}}`), &spec)
	if err != nil {
		t.Fatal(err)
	}

	if len(spec.Routes) != 1 || spec.Routes["web"].ToInternet == nil {
		t.Errorf("routes = %v, want one to the internet named web", spec.Routes)
	}
}

// TestDecodeRefuses checks what Decode refuses, and that its errors say why: ErrEmpty for no JSON,
// and a read error after the object wrapped.
func TestDecodeRefuses(t *testing.T) {
	errRead := errors.New("read failed")

	tests := []struct {
		name   string
		reader io.Reader
		want   string
		is     error
	}{
		{name: "nothing", reader: strings.NewReader(""), is: ErrEmpty},
		{name: "whitespace", reader: strings.NewReader(" \n"), is: ErrEmpty},
		{name: "null", reader: strings.NewReader("null"), want: "null"},
		{
			name:   "an unknown name",
			reader: strings.NewReader(`{"routes": {}, "bogus": 1}`),
			want:   "unknown object member",
		},
		{
			name:   "two objects",
			reader: strings.NewReader(`{"routes": {}} {}`),
			want:   "after top-level value",
		},
		{
			name:   "a read error after the object",
			reader: io.MultiReader(strings.NewReader("{}  "), iotest.ErrReader(errRead)),
			is:     errRead,
		},
		{
			name:   "invalid JSON",
			reader: strings.NewReader(`{"routes": {]}`),
			want:   "invalid character",
		},
		{name: "an array", reader: strings.NewReader(`[]`), want: "unmarshal JSON array"},
		{
			name:   "a name in another case",
			reader: strings.NewReader(`{"Routes": {}}`),
			want:   "unknown",
		},
		{
			name:   "a nested name in another case",
			reader: strings.NewReader(`{"routes": {"r": {"TO_HOST": {}}}}`),
			want:   "unknown",
		},
		{
			name:   "a name twice",
			reader: strings.NewReader(`{"routes": {"r": {"to_internet": {}}}, "routes": {}}`),
			want:   "duplicate",
		},
		{
			name: "a nested name twice",
			reader: strings.NewReader(
				`{"routes": {"r": {"to_host": {"internal_port": 1, "internal_port": 2}}}}`,
			),
			want: "duplicate",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			err := Decode(test.reader, &NamespaceSpec{})
			if err == nil || !strings.Contains(err.Error(), test.want) ||
				test.is != nil && !errors.Is(err, test.is) {
				t.Errorf("%v, want an error with %q that is %v", err, test.want, test.is)
			}
		})
	}
}
