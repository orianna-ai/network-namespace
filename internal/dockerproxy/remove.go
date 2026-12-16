//go:build linux

package dockerproxy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// removeTimeout bounds how long Remove takes.
const removeTimeout = time.Minute

// Remove removes the namespace's containers with their anonymous volumes, then its volumes, then
// its networks, as a namespace ends. It logs what it can't remove.
func (p *Proxy) Remove() {
	ctx, cancel := context.WithTimeout(context.Background(), removeTimeout)
	defer cancel()

	kinds := []struct {
		// list lists the objects of the kind.
		list string

		// remove removes one, by its ID.
		remove string
	}{
		{list: "/containers/json?all=1&filters=", remove: "/containers/%s?force=1&v=1"},
		{list: "/volumes?filters=", remove: "/volumes/%s"},
		{list: "/networks?filters=", remove: "/networks/%s"},
	}

	for _, kind := range kinds {
		ids, err := p.listIDs(ctx, kind.list+p.filters(nil))
		if err != nil {
			slog.Error("list the namespace's Docker objects", "path", kind.list, "err", err)
			continue
		}

		for _, id := range ids {
			path := fmt.Sprintf(kind.remove, url.PathEscape(id))
			if err := p.call(ctx, http.MethodDelete, path, nil, nil); err != nil {
				slog.Error("remove the namespace's Docker object", "path", path, "err", err)
			}
		}
	}
}

// listIDs lists the IDs, or for volumes the names, of the objects `path` lists.
func (p *Proxy) listIDs(ctx context.Context, path string) ([]string, error) {
	var raw json.RawMessage
	if err := p.call(ctx, http.MethodGet, path, nil, &raw); err != nil {
		return nil, err
	}

	var volumes struct {
		Volumes []struct{ Name string }
	}

	if strings.HasPrefix(strings.TrimSpace(string(raw)), "{") {
		if err := json.Unmarshal(raw, &volumes); err != nil {
			return nil, err
		}

		var names []string
		for _, volume := range volumes.Volumes {
			names = append(names, volume.Name)
		}

		return names, nil
	}

	var objects []struct{ ID string }
	if err := json.Unmarshal(raw, &objects); err != nil {
		return nil, err
	}

	var ids []string
	for _, object := range objects {
		ids = append(ids, object.ID)
	}

	return ids, nil
}

// createVolume creates the volume `name`, labelled with the namespace's name, unless it exists.
func (p *Proxy) createVolume(name string) error {
	labels := map[string]string{Label: p.Name}

	body, err := json.Marshal(map[string]any{"Name": name, "Labels": labels})
	if err != nil {
		return err
	}

	return p.call(p.ctx, http.MethodPost, "/volumes/create", strings.NewReader(string(body)), nil)
}

// call sends `body` with `method` to `path` on the Docker daemon, and decodes its answer into `v`
// unless `v` is nil.
func (p *Proxy) call(ctx context.Context, method, path string, body io.Reader, v any) error {
	ctx, cancel := context.WithTimeout(ctx, daemonTimeout)
	defer cancel()

	request, err := http.NewRequestWithContext(ctx, method, "http://"+daemonHost+path, body)
	if err != nil {
		return err
	}

	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}

	response, err := p.daemonTransport().RoundTrip(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()

	if response.StatusCode/100 != 2 {
		message, _ := io.ReadAll(io.LimitReader(response.Body, 1024))
		return errors.New(response.Status + ": " + strings.TrimSpace(string(message)))
	}

	if v == nil {
		return nil
	}

	return json.NewDecoder(response.Body).Decode(v)
}
