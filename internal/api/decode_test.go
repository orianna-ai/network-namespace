package api

import (
	"errors"
	"io"
	"strings"
	"testing"
	"testing/iotest"
)

func TestDecode(t *testing.T) {
	var config Config
	if err := Decode(strings.NewReader(`{"routes": [{"to_internet": {}}]}`), &config); err != nil {
		t.Fatal(err)
	}

	if len(config.Routes) != 1 || config.Routes[0].ToInternet == nil {
		t.Errorf("routes = %v, want one to the internet", config.Routes)
	}
}

func TestDecodeRefuses(t *testing.T) {
	tests := map[string]string{
		" \n":                        "empty",
		"null":                       "null",
		`{"routes": [], "bogus": 1}`: "unknown field",
		`{"routes": []} {}`:          "more after",
		`{"routes": [}`:              "invalid character",
		`[]`:                         "cannot unmarshal",
	}

	for json, want := range tests {
		err := Decode(strings.NewReader(json), &Config{})
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: %v, want an error with %q", json, err, want)
		}
	}
}

func TestDecodeNothingIsErrEmpty(t *testing.T) {
	if err := Decode(strings.NewReader(""), &Config{}); !errors.Is(err, ErrEmpty) {
		t.Errorf("decoding nothing: %v, want ErrEmpty", err)
	}
}

func TestDecodeKeepsReadErrors(t *testing.T) {
	errRead := errors.New("read failed")
	r := io.MultiReader(strings.NewReader("{}  "), iotest.ErrReader(errRead))

	if err := Decode(r, &Config{}); !errors.Is(err, errRead) {
		t.Errorf("a read error after the object: %v, want it wrapped", err)
	}
}
