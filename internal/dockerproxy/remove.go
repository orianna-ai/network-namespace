//go:build linux

package dockerproxy

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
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
