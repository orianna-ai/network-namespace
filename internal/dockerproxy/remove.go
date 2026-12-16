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

// objectKind is a kind of Docker object a namespace creates.
type objectKind struct {
	// list lists the objects of the kind, given a filter.
	list string

	// remove removes one, by its ID.
	remove string

	// ids reads the IDs, or for volumes the names, from what list answers.
	ids func(answer []byte) ([]string, error)
}

// objectKinds are the kinds of Docker objects Remove removes, in the order it removes them:
// containers with their anonymous volumes, then volumes, then networks.
var objectKinds = []objectKind{
	{list: "/containers/json?all=1&filters=", remove: "/containers/%s?force=1&v=1", ids: objectIDs},
	{list: "/volumes?filters=", remove: "/volumes/%s", ids: volumeNames},
	{list: "/networks?filters=", remove: "/networks/%s", ids: objectIDs},
}

// Remove removes the namespace's containers with their anonymous volumes, then its volumes, then
// its networks, as a namespace ends. It logs what it can't remove.
func (p *Proxy) Remove() {
	ctx, cancel := context.WithTimeout(context.Background(), removeTimeout)
	defer cancel()

	for _, kind := range objectKinds {
		ids, err := p.listIDs(ctx, kind)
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

// listIDs lists the IDs, or for volumes the names, of the namespace's objects of `kind`.
func (p *Proxy) listIDs(ctx context.Context, kind objectKind) ([]string, error) {
	var answer json.RawMessage
	if err := p.call(ctx, http.MethodGet, kind.list+p.filters(nil), nil, &answer); err != nil {
		return nil, err
	}

	return kind.ids(answer)
}

// objectIDs reads the IDs from a list of containers or networks.
func objectIDs(answer []byte) ([]string, error) {
	var objects []struct{ ID string }
	if err := json.Unmarshal(answer, &objects); err != nil {
		return nil, err
	}

	ids := make([]string, 0, len(objects))
	for _, object := range objects {
		ids = append(ids, object.ID)
	}

	return ids, nil
}

// volumeNames reads the names from a list of volumes.
func volumeNames(answer []byte) ([]string, error) {
	var volumes struct {
		Volumes []struct{ Name string }
	}
	if err := json.Unmarshal(answer, &volumes); err != nil {
		return nil, err
	}

	names := make([]string, 0, len(volumes.Volumes))
	for _, volume := range volumes.Volumes {
		names = append(names, volume.Name)
	}

	return names, nil
}

// createVolume creates the volume `name`, labelled with the namespace's name, unless it exists.
func (p *Proxy) createVolume(name string) error {
	labels := map[string]string{Label: p.namespace}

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

	response, err := p.transport.RoundTrip(request)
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
