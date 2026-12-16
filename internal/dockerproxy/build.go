//go:build linux

package dockerproxy

import (
	"bytes"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strings"
)

// checkBuild refuses a build whose steps would run on the host's network, or on the network of a
// container another namespace created. Docker reads the build's network mode from the query, and
// from the body too if it's a form, so every value in both is checked.
func (p *Proxy) checkBuild(r *http.Request) error {
	form, err := buildForm(r)
	if err != nil {
		return fmt.Errorf("build options: %w", err)
	}

	for _, mode := range form["networkmode"] {
		if err := p.checkNetwork(mode); err != nil {
			return err
		}
	}

	return nil
}

// buildForm is a build request's options: its query, and its body if that's a form, which it
// reads and puts back for the daemon.
func buildForm(r *http.Request) (url.Values, error) {
	form := r.URL.Query()

	mediaType, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if mediaType != "application/x-www-form-urlencoded" {
		return form, nil
	}

	body, err := io.ReadAll(r.Body)
	r.Body.Close()

	if err != nil {
		return nil, err
	}

	r.Body = io.NopCloser(bytes.NewReader(body))

	posted, err := url.ParseQuery(string(body))
	if err != nil {
		return nil, err
	}

	for key, values := range posted {
		form[key] = append(form[key], values...)
	}

	return form, nil
}

// checkNetwork refuses the network mode `mode` if it's the host's network, which has the host's
// ports, or the network of a container another namespace created, which has that namespace's.
func (p *Proxy) checkNetwork(mode string) error {
	if strings.EqualFold(mode, "host") {
		return fmt.Errorf(
			"network mode %s isn't supported: it can use every port of the host, not only the "+
				"namespace's own",
			mode,
		)
	}

	id, ok := strings.CutPrefix(mode, "container:")
	if !ok {
		return nil
	}

	owner, err := p.containerOwner(id)
	if err != nil {
		return fmt.Errorf("network mode %s: %w", mode, err)
	}

	if owner != p.Name {
		return fmt.Errorf(
			"network mode %s isn't supported: container %s wasn't created in this namespace",
			mode,
			id,
		)
	}

	return nil
}
