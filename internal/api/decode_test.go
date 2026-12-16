package api

import (
	"errors"
	"io"
	"strings"
	"testing"
	"testing/iotest"
)

func TestDecode(t *testing.T) {
	var spec NamespaceSpec
	if err := Decode(strings.NewReader(`{"routes": [{"to_internet": {}}]}`), &spec); err != nil {
		t.Fatal(err)
	}

	if len(spec.Routes) != 1 || spec.Routes[0].ToInternet == nil {
		t.Errorf("routes = %v, want one to the internet", spec.Routes)
	}
}

func TestDecodeRefuses(t *testing.T) {
	tests := []struct {
		name string
		json string
		want string
	}{
		{"whitespace", " \n", "empty"},
		{"null", "null", "null"},
		{"an unknown name", `{"routes": [], "bogus": 1}`, "unknown object member"},
		{"two objects", `{"routes": []} {}`, "more after"},
		{"invalid JSON", `{"routes": [}`, "invalid character"},
		{"an array", `[]`, "unmarshal JSON array"},
		{"a name in another case", `{"Routes": []}`, "unknown"},
		{"a nested name in another case", `{"routes": [{"TO_HOST": {}}]}`, "unknown"},
		{"a name twice", `{"routes": [{"to_internet": {}}], "routes": []}`, "duplicate"},
		{
			"a nested name twice",
			`{"routes": [{"to_host": {"internal_port": 1, "internal_port": 2}}]}`,
			"duplicate",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			err := Decode(strings.NewReader(test.json), &NamespaceSpec{})
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Errorf("%q: %v, want an error with %q", test.json, err, test.want)
			}
		})
	}
}

func TestDecodeNothingIsErrEmpty(t *testing.T) {
	if err := Decode(strings.NewReader(""), &NamespaceSpec{}); !errors.Is(err, ErrEmpty) {
		t.Errorf("decoding nothing: %v, want ErrEmpty", err)
	}
}

func TestDecodeKeepsReadErrors(t *testing.T) {
	errRead := errors.New("read failed")
	r := io.MultiReader(strings.NewReader("{}  "), iotest.ErrReader(errRead))

	if err := Decode(r, &NamespaceSpec{}); !errors.Is(err, errRead) {
		t.Errorf("a read error after the object: %v, want it wrapped", err)
	}
}
