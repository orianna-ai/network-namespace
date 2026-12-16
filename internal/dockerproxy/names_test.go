//go:build linux

package dockerproxy

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

// fullID is a container's full ID.
const fullID = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

// fakeNames are the names of the namespace a, on a daemon that has the objects `existing`, as
// their inspect paths, and whose container db.a is named /db.a. An object another namespace
// created is its path, "=", and that namespace's name.
func fakeNames(existing ...string) *names {
	owners := map[string]string{}

	for _, entry := range existing {
		path, owner, _ := strings.Cut(entry, "=")
		owners[path] = owner
	}

	return &names{
		namespace: "a",
		get: func(path string, v any) error {
			owner, ok := owners[path]
			if !ok {
				return errors.New("404 Not Found")
			}

			if v == nil {
				return nil
			}

			labels := map[string]string{Label: owner}

			return remarshal(map[string]any{
				"Name": "/db.a", "Labels": labels, "Config": map[string]any{"Labels": labels},
			}, v)
		},
	}
}

// remarshal decodes `from`, encoded as JSON, into `to`.
func remarshal(from, to any) error {
	encoded, err := json.Marshal(from)
	if err != nil {
		return err
	}

	return json.Unmarshal(encoded, to)
}

func TestScopeRequest(t *testing.T) {
	tests := []struct {
		name      string
		method    string
		target    string
		body      string
		existing  []string
		wantPath  string
		wantQuery string
		wantBody  string
	}{
		{
			name:     "the namespace's own container",
			method:   http.MethodGet,
			target:   "/v1.47/containers/db/logs",
			existing: []string{"/containers/db.a/json"},
			wantPath: "/v1.47/containers/db.a/logs",
		},
		{
			name:     "a container the namespace has none of",
			method:   http.MethodGet,
			target:   "/containers/db/json",
			wantPath: "/containers/db/json",
		},
		{
			name:     "a short ID",
			method:   http.MethodPost,
			target:   "/containers/0123456789ab/start",
			wantPath: "/containers/0123456789ab/start",
		},
		{
			name:     "a name that looks like a short ID",
			method:   http.MethodDelete,
			target:   "/containers/deadbeefcafe",
			existing: []string{"/containers/deadbeefcafe.a/json"},
			wantPath: "/containers/deadbeefcafe.a",
		},
		{
			name:     "a full ID",
			method:   http.MethodPost,
			target:   "/containers/" + fullID + "/start",
			existing: []string{"/containers/" + fullID + "/json"},
			wantPath: "/containers/" + fullID + "/start",
		},
		{
			name:     "another namespace's container",
			method:   http.MethodDelete,
			target:   "/containers/db.b",
			existing: []string{"/containers/db.b/json=b"},
			wantPath: "/containers/db.b.a",
		},
		{
			name:     "another namespace's network",
			method:   http.MethodGet,
			target:   "/networks/app.b",
			existing: []string{"/networks/app.b=b"},
			wantPath: "/networks/app.b.a",
		},
		{
			name:     "the namespace's own container, by an ID",
			method:   http.MethodPost,
			target:   "/containers/" + fullID + "/start",
			existing: []string{"/containers/" + fullID + "/json=a"},
			wantPath: "/containers/" + fullID + "/start",
		},
		{
			name:     "a volume",
			method:   http.MethodDelete,
			target:   "/volumes/data",
			existing: []string{"/volumes/data.a"},
			wantPath: "/volumes/data.a",
		},
		{
			name:      "a list",
			method:    http.MethodGet,
			target:    `/containers/json?filters={"label":["x=y"]}`,
			wantPath:  "/containers/json",
			wantQuery: `filters={"label":{"network-namespace.name=a":true,"x=y":true}}`,
		},
		{
			name:     "a list by name",
			method:   http.MethodGet,
			target:   `/containers/json?filters={"name":{"^/?db$":true,"web":true,"a\\$":true}}`,
			wantPath: "/containers/json",
			wantQuery: `filters={"label":{"network-namespace.name=a":true},` +
				`"name":{"^/?db(?:\\.a)?$":true,"a\\$":true,"web":true}}`,
		},
		{
			name:      "a prune",
			method:    http.MethodPost,
			target:    "/volumes/prune",
			wantPath:  "/volumes/prune",
			wantQuery: `filters={"label":{"network-namespace.name=a":true}}`,
		},
		{
			name:      "a rename",
			method:    http.MethodPost,
			target:    "/containers/db/rename?name=db2",
			existing:  []string{"/containers/db.a/json"},
			wantPath:  "/containers/db.a/rename",
			wantQuery: "name=db2.a",
		},
		{
			name:      "a container create",
			method:    http.MethodPost,
			target:    "/containers/create?name=db",
			body:      `{"HostConfig":{"Binds":["data:/d","/src:/s"],"NetworkMode":"app"}}`,
			existing:  []string{"/networks/app.a"},
			wantPath:  "/containers/create",
			wantQuery: "name=db.a",
			wantBody: `{"HostConfig":{"Binds":["data.a:/d","/src:/s"],"NetworkMode":"app.a"},` +
				`"NetworkingConfig":{"EndpointsConfig":{"app.a":{"Aliases":["db"]}}}}`,
		},
		{
			name:      "a container create on a builtin network",
			method:    http.MethodPost,
			target:    "/containers/create?name=db",
			body:      `{"HostConfig":{"NetworkMode":"bridge"}}`,
			wantPath:  "/containers/create",
			wantQuery: "name=db.a",
			wantBody:  `{"HostConfig":{"NetworkMode":"bridge"}}`,
		},
		{
			name:     "a container create mounting the host's volume",
			method:   http.MethodPost,
			target:   "/containers/create",
			body:     `{"HostConfig":{"Mounts":[{"Type":"volume","Source":"shared"}]}}`,
			existing: []string{"/volumes/shared"},
			wantPath: "/containers/create",
			wantBody: `{"HostConfig":{"Mounts":[{"Source":"shared","Type":"volume"}]}}`,
		},
		{
			name:     "a container create mounting another namespace's volume",
			method:   http.MethodPost,
			target:   "/containers/create",
			body:     `{"HostConfig":{"Binds":["data.b:/d"],"VolumesFrom":["db.b"]}}`,
			existing: []string{"/volumes/data.b=b", "/containers/db.b/json=b"},
			wantPath: "/containers/create",
			wantBody: `{"HostConfig":{"Binds":["data.b.a:/d"],"VolumesFrom":["db.b.a"]}}`,
		},
		{
			name:     "a container create on another container's network",
			method:   http.MethodPost,
			target:   "/containers/create",
			body:     `{"HostConfig":{"NetworkMode":"container:db","VolumesFrom":["db:ro"]}}`,
			existing: []string{"/containers/db.a/json"},
			wantPath: "/containers/create",
			wantBody: `{"HostConfig":{"NetworkMode":"container:db.a","VolumesFrom":["db.a:ro"]}}`,
		},
		{
			name:     "a network create",
			method:   http.MethodPost,
			target:   "/networks/create",
			body:     `{"Name":"app"}`,
			wantPath: "/networks/create",
			wantBody: `{"Name":"app.a"}`,
		},
		{
			name:     "a connect",
			method:   http.MethodPost,
			target:   "/networks/app/connect",
			body:     `{"Container":"db"}`,
			existing: []string{"/networks/app.a", "/containers/db.a/json"},
			wantPath: "/networks/app.a/connect",
			wantBody: `{"Container":"db.a","EndpointConfig":{"Aliases":["db"]}}`,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			r := httptest.NewRequest(test.method, test.target, strings.NewReader(test.body))

			if err := fakeNames(test.existing...).scopeRequest(r); err != nil {
				t.Fatal(err)
			}

			body, _ := io.ReadAll(r.Body)
			query, _ := url.QueryUnescape(r.URL.RawQuery)

			if r.URL.Path != test.wantPath || query != test.wantQuery ||
				test.wantBody != "" && string(body) != test.wantBody {
				t.Errorf("got %s?%s %s, want %s?%s %s", r.URL.Path, query, body, test.wantPath,
					test.wantQuery, test.wantBody)
			}
		})
	}
}

func TestScopeRequestRefusesBadFilters(t *testing.T) {
	r := httptest.NewRequest(http.MethodGet, "/containers/json?filters=nope", nil)

	if err := fakeNames().scopeRequest(r); err == nil {
		t.Error("passed filters that aren't JSON")
	}
}

func TestUnscopeResponse(t *testing.T) {
	tests := []struct {
		name   string
		method string
		target string
		body   string
		want   string
	}{
		{
			name:   "a list of containers",
			method: http.MethodGet,
			target: "/v1.47/containers/json",
			body: `[{"Names":["/db.a"],"HostConfig":{"NetworkMode":"app.a"},` +
				`"NetworkSettings":{"Networks":{"app.a":{}}},"Mounts":[{"Name":"data.a"}],` +
				`"SizeRw":12345678901234}]`,
			want: `[{"HostConfig":{"NetworkMode":"app"},"Mounts":[{"Name":"data"}],` +
				`"Names":["/db"],"NetworkSettings":{"Networks":{"app":{}}},` +
				`"SizeRw":12345678901234}]`,
		},
		{
			name:   "a container",
			method: http.MethodGet,
			target: "/containers/db.a/json",
			body:   `{"Name":"/db.a"}`,
			want:   `{"Name":"/db"}`,
		},
		{
			name:   "a network",
			method: http.MethodGet,
			target: "/networks/app.a",
			body:   `{"Name":"app.a","Containers":{"0123":{"Name":"db.a"}}}`,
			want:   `{"Containers":{"0123":{"Name":"db"}},"Name":"app"}`,
		},
		{
			name:   "a list of volumes",
			method: http.MethodGet,
			target: "/volumes",
			body:   `{"Volumes":[{"Name":"data.a"},{"Name":"other"}]}`,
			want:   `{"Volumes":[{"Name":"data"},{"Name":"other"}]}`,
		},
		{
			name:   "a created volume",
			method: http.MethodPost,
			target: "/volumes/create",
			body:   `{"Name":"data.a"}`,
			want:   `{"Name":"data"}`,
		},
		{
			name:   "events",
			method: http.MethodGet,
			target: "/v1.47/events",
			body: `{"Type":"container","Actor":{"ID":"0123","Attributes":{"name":"db.a"}},` +
				`"timeNano":1765000000123456789}` + "\n" +
				`{"Type":"volume","Actor":{"ID":"data.a","Attributes":{"driver":"local"}}}` +
				"\n" + `{"Type":"image","Actor":{"ID":"x.a","Attributes":{"name":"x.a"}}}`,
			want: `{"Actor":{"Attributes":{"name":"db"},"ID":"0123"},"Type":"container",` +
				`"timeNano":1765000000123456789}` + "\n" +
				`{"Actor":{"Attributes":{"driver":"local"},"ID":"data"},"Type":"volume"}` + "\n" +
				`{"Actor":{"Attributes":{"name":"x.a"},"ID":"x.a"},"Type":"image"}` + "\n",
		},
		{
			name:   "a network prune",
			method: http.MethodPost,
			target: "/v1.47/networks/prune",
			body:   `{"NetworksDeleted":["app.a","other"]}`,
			want:   `{"NetworksDeleted":["app","other"]}`,
		},
		{
			name:   "a volume prune",
			method: http.MethodPost,
			target: "/volumes/prune",
			body:   `{"SpaceReclaimed":12345678901234,"VolumesDeleted":["data.a"]}`,
			want:   `{"SpaceReclaimed":12345678901234,"VolumesDeleted":["data"]}`,
		},
		{
			name:   "a container's logs",
			method: http.MethodGet,
			target: "/containers/db.a/logs",
			body:   "db.a started",
			want:   "db.a started",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			response := &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{},
				Body:       io.NopCloser(strings.NewReader(test.body)),
				Request:    httptest.NewRequest(test.method, test.target, nil),
			}

			if err := fakeNames().unscopeResponse(response); err != nil {
				t.Fatal(err)
			}

			if body, _ := io.ReadAll(response.Body); string(body) != test.want {
				t.Errorf("got %s, want %s", body, test.want)
			}
		})
	}
}

// BenchmarkScopeRequest measures the work the proxy adds to a container create, a typical
// Compose request, apart from the daemon's answers to its lookups, which a fake answers here.
func BenchmarkScopeRequest(b *testing.B) {
	n := fakeNames("/networks/app_default.a", "/volumes/app_data.a")
	body := `{"Image":"postgres","HostConfig":{"Binds":["app_data:/var/lib/postgresql/data"],` +
		`"NetworkMode":"app_default"},"NetworkingConfig":{"EndpointsConfig":{"app_default":{}}}}`

	for b.Loop() {
		r := httptest.NewRequest(
			http.MethodPost,
			"/v1.47/containers/create?name=app-db-1",
			strings.NewReader(body),
		)

		if err := n.scopeRequest(r); err != nil {
			b.Fatal(err)
		}
	}
}
