//go:build linux

package dockerproxy

import (
	"net/http"
	"slices"
	"strings"
	"testing"
)

// TestBuildNetworkMode checks that a build on the host's network, or on another namespace's
// container's network, is refused, wherever Docker would read its network mode from, and that
// other builds reach the daemon with their body.
func TestBuildNetworkMode(t *testing.T) {
	const (
		tar  = "application/x-tar"
		form = "application/x-www-form-urlencoded"
	)

	tests := []struct {
		name        string
		query       string
		contentType string
		body        string
		refused     bool
	}{
		{
			name:        "the host's network",
			query:       "networkmode=host",
			contentType: tar,
			body:        "tar",
			refused:     true,
		},
		{
			name:    "the host's network, second",
			query:   "networkmode=default&networkmode=host",
			refused: true,
		},
		{
			name:        "the host's network, in a form body",
			query:       "remote=git",
			contentType: form,
			body:        "networkmode=host",
			refused:     true,
		},
		{
			name:    "another namespace's container's network",
			query:   "networkmode=container:theirs",
			refused: true,
		},
		{
			name:    "a missing container's network",
			query:   "networkmode=container:gone",
			refused: true,
		},
		{
			name:        "the default network",
			query:       "networkmode=default",
			contentType: tar,
			body:        "tar",
		},
		{name: "no network mode", contentType: tar, body: "tar"},
		{name: "its own container's network", query: "networkmode=container:mine"},
		{name: "a form body without a network mode", contentType: form, body: "remote=git"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			proxy, docker, _ := newProxy(t)
			address := startProxy(t, proxy)

			response, err := http.Post(
				"http://"+address+"/v1.47/build?"+test.query,
				test.contentType,
				strings.NewReader(test.body),
			)
			if err != nil {
				t.Fatal(err)
			}

			response.Body.Close()

			want, status := []string{"POST /v1.47/build " + test.body}, http.StatusCreated
			if test.refused {
				want, status = nil, http.StatusBadRequest
			}

			if response.StatusCode != status {
				t.Errorf("got %d, want %d", response.StatusCode, status)
			}

			if passed := docker.passed(); !slices.Equal(passed, want) {
				t.Errorf("the daemon got %q, want %q", passed, want)
			}
		})
	}
}
