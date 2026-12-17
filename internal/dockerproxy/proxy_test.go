//go:build linux

package dockerproxy

import (
	"bufio"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// TestHandler checks the requests the proxy refuses, and that only those it allows reach the
// daemon.
func TestHandler(t *testing.T) {
	proxy, docker, _ := newProxy(t)
	address := startProxy(t, proxy)

	tests := []struct {
		name   string
		path   string
		body   string
		status int
	}{
		{name: "a swarm init", path: "/swarm/init", body: `{}`, status: http.StatusForbidden},
		{name: "a swarm join", path: "/v1.47/swarm/join", body: `{}`, status: http.StatusForbidden},
		{
			name:   "a service create",
			path:   "/services/create",
			body:   `{}`,
			status: http.StatusForbidden,
		},
		{
			name:   "a service update",
			path:   "/v1.47/services/web/update",
			body:   `{}`,
			status: http.StatusForbidden,
		},
		{
			name:   "a path that isn't clean",
			path:   "//v1.47/./services/create",
			body:   `{}`,
			status: http.StatusForbidden,
		},
		{
			name:   "a non-local address",
			path:   "/v1.47/containers/create",
			body:   `{"HostConfig":{"PortBindings":{"80/tcp":[{"HostIp":"10.0.0.5"}]}}}`,
			status: http.StatusBadRequest,
		},
		{
			name:   "the host's network",
			path:   "/containers/create",
			body:   `{"HostConfig":{"NetworkMode":"host"}}`,
			status: http.StatusBadRequest,
		},
		{name: "a swarm leave", path: "/v1.47/swarm/leave", body: `{}`, status: http.StatusCreated},
		{
			name:   "a container create",
			path:   "/v1.47/containers/create",
			body:   `{}`,
			status: http.StatusCreated,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			response, err := http.Post(
				"http://"+address+test.path,
				"application/json",
				strings.NewReader(test.body),
			)
			if err != nil {
				t.Fatal(err)
			}

			var message struct{ Message string }

			decodeErr := json.NewDecoder(response.Body).Decode(&message)
			response.Body.Close()

			if response.StatusCode != test.status {
				t.Errorf("%s: got %d, want %d", test.path, response.StatusCode, test.status)
			}

			if test.status/100 == 4 && (decodeErr != nil || message.Message == "") {
				t.Errorf("%s: no Docker-style error message: %v", test.path, decodeErr)
			}
		})
	}

	want := []string{
		"POST /v1.47/swarm/leave {}",
		`POST /v1.47/containers/create {"Labels":{"network-namespace.name":"a"}}`,
	}
	if passed := docker.passed(); !slices.Equal(passed, want) {
		t.Errorf("the daemon got %q, want %q", passed, want)
	}
}

// eventually reports whether `done` returns true within `timeout`.
func eventually(done func() bool, timeout time.Duration) bool {
	for deadline := time.Now().Add(timeout); time.Now().Before(deadline); {
		if done() {
			return true
		}

		time.Sleep(10 * time.Millisecond)
	}

	return false
}

// fakeContainer is a container the fake Docker daemon has.
type fakeContainer struct {
	// Labels are the container's labels.
	Labels map[string]string

	// Running reports whether the container runs.
	Running bool

	// Ports are where the container publishes its ports.
	Ports map[string][]binding
}

// fakeDocker serves the parts of the Docker API the proxy calls itself, and records the requests
// it passes through.
type fakeDocker struct {
	// containers are the daemon's containers, by ID.
	containers map[string]fakeContainer

	// mu guards requests.
	mu sync.Mutex

	// requests are the requests passed through, as "METHOD path body".
	requests []string
}

func (f *fakeDocker) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/images/nginx/json":
		_, _ = io.WriteString(w, `{"Config":{"ExposedPorts":{"80/tcp":{}}}}`)

	case r.Method == http.MethodGet && r.URL.Path == "/containers/json":
		var list []map[string]string

		for id, container := range f.containers {
			if container.Running && container.Labels[Label] == "a" {
				list = append(list, map[string]string{"Id": id})
			}
		}

		_ = json.NewEncoder(w).Encode(list)

	case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/containers/"):
		id := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/containers/"), "/json")

		container, ok := f.containers[id]
		if !ok {
			http.NotFound(w, r)
			return
		}

		_ = json.NewEncoder(w).Encode(map[string]any{
			"Id":              id,
			"Config":          map[string]any{"Labels": container.Labels},
			"State":           map[string]any{"Running": container.Running},
			"NetworkSettings": map[string]any{"Ports": container.Ports},
		})

	case r.Method == http.MethodGet && (strings.HasPrefix(r.URL.Path, "/volumes/") ||
		strings.HasPrefix(r.URL.Path, "/networks/")):
		http.NotFound(w, r)

	case r.Method == http.MethodGet && r.URL.Path == "/events":
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		<-r.Context().Done()

	case r.URL.Path == "/containers/live/attach":
		conn, _, err := w.(http.Hijacker).Hijack()
		if err != nil {
			return
		}

		_, _ = io.WriteString(conn, "HTTP/1.1 101 UPGRADED\r\nConnection: Upgrade\r\n"+
			"Upgrade: tcp\r\n\r\n")
		_, _ = io.Copy(io.Discard, conn)
		_ = conn.Close()

	case strings.HasSuffix(r.URL.Path, "/attach"):
		http.Error(w, `{"message":"no such container"}`, http.StatusNotFound)

	default:
		body, _ := io.ReadAll(r.Body)

		f.mu.Lock()
		f.requests = append(f.requests, r.Method+" "+r.URL.Path+" "+string(body))
		f.mu.Unlock()

		w.WriteHeader(http.StatusCreated)
		_, _ = io.WriteString(w, `{"Id":"new"}`)
	}
}

// passed is the requests passed through so far.
func (f *fakeDocker) passed() []string {
	f.mu.Lock()
	defer f.mu.Unlock()

	return slices.Clone(f.requests)
}

// fakeOutbound records the forwards the proxy makes.
type fakeOutbound struct {
	// mu guards ports.
	mu sync.Mutex

	// ports are the forwards, by port.
	ports map[uint16]fakeForward
}

// fakeForward is a forward fakeOutbound records.
type fakeForward struct {
	// Port is the port inside.
	Port uint16

	// Target is the address on the host it reaches.
	Target netip.AddrPort

	// Owner is the container it forwards.
	Owner string
}

func (f *fakeOutbound) Add(port uint16, target netip.AddrPort, owner string) error {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.ports[port] = fakeForward{Port: port, Target: target, Owner: owner}

	return nil
}

func (f *fakeOutbound) RemoveOwner(owner string) {
	f.mu.Lock()
	defer f.mu.Unlock()

	for port, forward := range f.ports {
		if forward.Owner == owner {
			delete(f.ports, port)
		}
	}
}

func (f *fakeOutbound) Owners() []string {
	f.mu.Lock()
	defer f.mu.Unlock()

	owners := make([]string, 0, len(f.ports))
	for _, forward := range f.ports {
		owners = append(owners, forward.Owner)
	}

	slices.Sort(owners)

	return slices.Compact(owners)
}

// forwards lists the forwards, by port.
func (f *fakeOutbound) forwards() []fakeForward {
	f.mu.Lock()
	defer f.mu.Unlock()

	return slices.SortedFunc(maps.Values(f.ports), func(a, b fakeForward) int {
		return cmp.Compare(a.Port, b.Port)
	})
}

// testContainers are the fake daemon's containers: one of namespace a's, one of b's, and one the
// host started.
var testContainers = map[string]fakeContainer{
	"mine": {
		Labels:  map[string]string{Label: "a"},
		Running: true,
		Ports: map[string][]binding{
			"80/tcp": {{HostIP: "127.0.0.2", HostPort: "8080"}},
			"53/udp": {{HostIP: "127.0.0.2", HostPort: "5353"}},
		},
	},
	"theirs": {
		Labels:  map[string]string{Label: "b"},
		Running: true,
		Ports:   map[string][]binding{"80/tcp": {{HostIP: "127.0.0.2", HostPort: "8081"}}},
	},
	"hosts": {
		Running: true,
		Ports:   map[string][]binding{"80/tcp": {{HostIP: "127.0.0.2", HostPort: "8082"}}},
	},
}

// newProxy returns namespace a's proxy, publishing on 127.0.0.2, in front of a fake daemon.
func newProxy(t *testing.T) (*Proxy, *fakeDocker, *fakeOutbound) {
	t.Helper()

	docker := &fakeDocker{containers: testContainers}
	server := httptest.NewServer(docker)
	t.Cleanup(server.Close)

	outbound := &fakeOutbound{ports: map[uint16]fakeForward{}}

	proxy, err := New(
		"a",
		netip.MustParseAddr("127.0.0.2"),
		"tcp://"+server.Listener.Addr().String(),
		outbound,
	)
	if err != nil {
		t.Fatal(err)
	}

	return proxy, docker, outbound
}

// startProxy starts `proxy` on a free port, and returns its address.
func startProxy(t *testing.T, proxy *Proxy) string {
	t.Helper()

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}

	proxy.Start(listener)
	t.Cleanup(proxy.Close)

	return listener.Addr().String()
}

// TestCloseEndsConnections checks that Close ends the requests in flight and the connections it
// tunnels, so none outlives the route to Docker.
func TestCloseEndsConnections(t *testing.T) {
	tests := []struct {
		name    string
		request string
	}{
		{
			name:    "a stream",
			request: "GET /events HTTP/1.1\r\nHost: docker\r\n\r\n",
		},
		{
			name: "a tunnel",
			request: "POST /containers/live/attach HTTP/1.1\r\nHost: docker\r\n" +
				"Connection: Upgrade\r\nUpgrade: tcp\r\nContent-Length: 0\r\n\r\n",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			proxy, _, _ := newProxy(t)
			address := startProxy(t, proxy)

			conn, err := net.Dial("tcp", address)
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()

			_, _ = io.WriteString(conn, test.request)
			_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))

			reader := bufio.NewReader(conn)

			response, err := http.ReadResponse(reader, nil)
			if err != nil {
				t.Fatal(err)
			}

			closed := make(chan struct{})

			go func() {
				proxy.Close()
				close(closed)
			}()

			_, err = io.Copy(io.Discard, io.MultiReader(response.Body, reader))
			if timeout, ok := errors.AsType[net.Error](err); ok && timeout.Timeout() {
				t.Errorf("the connection didn't end: %v", err)
			}

			select {
			case <-closed:
			case <-time.After(5 * time.Second):
				t.Error("Close didn't return")
			}
		})
	}
}

// TestCloseFreesTheAddress checks that once Close returns, the proxy's address is free to listen
// on again, even when Close comes right after Start, as when a change to the route to Docker
// keeps its internal port.
func TestCloseFreesTheAddress(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}

	address := listener.Addr().String()

	for range 100 {
		proxy, _, _ := newProxy(t)
		proxy.Start(listener)
		proxy.Close()

		if listener, err = net.Listen("tcp", address); err != nil {
			t.Fatalf("listen again after Close: %v", err)
		}
	}

	listener.Close()
}

// TestLabelsVolumesAndNetworks checks that the volumes and networks created inside are labelled
// with the namespace, as containers are, so that it removes them when it ends.
func TestLabelsVolumesAndNetworks(t *testing.T) {
	tests := []struct {
		name string
		path string
		body string
	}{
		{name: "network", path: "/v1.47/networks/create", body: `{"Name":"app_default"}`},
		{name: "volume", path: "/volumes/create", body: `{"Name":"app_pgdata","Labels":{"x":"y"}}`},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			proxy, docker, _ := newProxy(t)
			address := startProxy(t, proxy)

			response, err := http.Post("http://"+address+test.path, "application/json",
				strings.NewReader(test.body))
			if err != nil {
				t.Fatal(err)
			}

			response.Body.Close()

			requests := docker.passed()
			labelled := `"network-namespace.name":"a"`

			if len(requests) != 1 || !strings.Contains(requests[0], labelled) {
				t.Errorf("passed %q, want the create labelled", requests)
			}
		})
	}
}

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

// TestRewriteCreateBody checks that published ports are pinned to the namespace's Docker address.
func TestRewriteCreateBody(t *testing.T) {
	tests := []struct {
		name string
		body string
		want map[string][]map[string]string
	}{
		{
			name: "wildcard, loopback and empty addresses move to the namespace's address",
			body: `{"Image":"postgres","HostConfig":{"PortBindings":{
				"5432/tcp":[{"HostIp":"","HostPort":"5432"}],
				"6432/tcp":[{"HostIp":"0.0.0.0","HostPort":"6432"}],
				"7432/tcp":[{"HostIp":"127.0.0.1","HostPort":"7432"}],
				"8432/tcp":[{"HostIp":"::1","HostPort":"8432"}]}}}`,
			want: map[string][]map[string]string{
				"5432/tcp": {{"HostIp": "127.0.0.2", "HostPort": "5432"}},
				"6432/tcp": {{"HostIp": "127.0.0.2", "HostPort": "6432"}},
				"7432/tcp": {{"HostIp": "127.0.0.2", "HostPort": "7432"}},
				"8432/tcp": {{"HostIp": "127.0.0.2", "HostPort": "8432"}},
			},
		},
		{
			name: "every loopback address moves, another namespace's too",
			body: `{"HostConfig":{"PortBindings":{
				"79/tcp":[{"HostIp":"127.0.0.3","HostPort":"79"}],
				"80/tcp":[{"HostIp":"127.0.0.5","HostPort":"80"}],
				"81/tcp":[{"HostIp":"::ffff:127.0.0.1","HostPort":"81"}],
				"82/tcp":[{"HostIp":"0:0:0:0:0:0:0:0","HostPort":"82"}]}}}`,
			want: map[string][]map[string]string{
				"79/tcp": {{"HostIp": "127.0.0.2", "HostPort": "79"}},
				"80/tcp": {{"HostIp": "127.0.0.2", "HostPort": "80"}},
				"81/tcp": {{"HostIp": "127.0.0.2", "HostPort": "81"}},
				"82/tcp": {{"HostIp": "127.0.0.2", "HostPort": "82"}},
			},
		},
		{
			name: "the namespace's own address is kept",
			body: `{"HostConfig":{"PortBindings":{
				"80/tcp":[{"HostIp":"127.0.0.2","HostPort":"8080"}]}}}`,
			want: map[string][]map[string]string{
				"80/tcp": {{"HostIp": "127.0.0.2", "HostPort": "8080"}},
			},
		},
		{
			name: "bindings that end up the same are published once",
			body: `{"HostConfig":{"PortBindings":{
				"80/tcp":[{"HostIp":"0.0.0.0","HostPort":"80"},{"HostIp":"::","HostPort":"80"}],
				"81/tcp":[{"HostIp":"127.0.0.1","HostPort":"81"},{"HostIp":"::1","HostPort":"81"}],
				"82/tcp":[{"HostIp":"","HostPort":"82"},{"HostIp":"","HostPort":"83"}]}}}`,
			want: map[string][]map[string]string{
				"80/tcp": {{"HostIp": "127.0.0.2", "HostPort": "80"}},
				"81/tcp": {{"HostIp": "127.0.0.2", "HostPort": "81"}},
				"82/tcp": {
					{"HostIp": "127.0.0.2", "HostPort": "82"},
					{"HostIp": "127.0.0.2", "HostPort": "83"},
				},
			},
		},
		{
			name: "-P binds the image's and the request's exposed ports",
			body: `{"Image":"nginx","ExposedPorts":{"9000/tcp":{}},
				"HostConfig":{"PublishAllPorts":true}}`,
			want: map[string][]map[string]string{
				"80/tcp":   {{"HostIp": "127.0.0.2", "HostPort": ""}},
				"9000/tcp": {{"HostIp": "127.0.0.2", "HostPort": ""}},
			},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			proxy, _, _ := newProxy(t)

			var got struct {
				PortBindings    map[string][]map[string]string
				PublishAllPorts bool
			}
			rewrite(t, proxy, test.body, "HostConfig", &got)

			if !reflect.DeepEqual(got.PortBindings, test.want) {
				t.Errorf("got %v, want %v", got.PortBindings, test.want)
			}

			if got.PublishAllPorts {
				t.Error("PublishAllPorts is still on")
			}
		})
	}
}

// TestRewriteCreateBodyRefuses checks that a create request that could reach past the namespace, or
// that isn't a JSON object, is refused.
func TestRewriteCreateBodyRefuses(t *testing.T) {
	tests := []struct {
		name string
		body string
	}{
		{
			name: "a non-local address",
			body: `{"HostConfig":{"PortBindings":{
			"80/tcp":[{"HostIp":"10.0.0.5","HostPort":"80"}]}}}`,
		},
		{
			name: "a non-local IPv6 address",
			body: `{"HostConfig":{"PortBindings":{
			"80/tcp":[{"HostIp":"2001:db8::1","HostPort":"80"}]}}}`,
		},
		{
			name: "an address that doesn't parse",
			body: `{"HostConfig":{"PortBindings":{
			"80/tcp":[{"HostIp":"localhost","HostPort":"80"}]}}}`,
		},
		{name: "the host's network", body: `{"HostConfig":{"NetworkMode":"host"}}`},
		{
			name: "another namespace's container's network",
			body: `{"HostConfig":{"NetworkMode":"container:theirs"}}`,
		},
		{
			name: "the host's container's network",
			body: `{"HostConfig":{"NetworkMode":"container:hosts"}}`,
		},
		{
			name: "a missing container's network",
			body: `{"HostConfig":{"NetworkMode":"container:gone"}}`,
		},
		{name: "not an object", body: `[]`},
		{name: "a HostConfig that isn't an object", body: `{"HostConfig":[]}`},
		{name: "labels that aren't strings", body: `{"Labels":{"a":1}}`},
		{name: "a NetworkMode that isn't a string", body: `{"HostConfig":{"NetworkMode":1}}`},
		{
			name: "VolumeOptions that aren't an object",
			body: `{"HostConfig":{"Mounts":[{"Type":"volume","VolumeOptions":[]}]}}`,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			proxy, _, _ := newProxy(t)

			if rewritten, err := proxy.rewriteCreateBody([]byte(test.body)); err == nil {
				t.Errorf("got %s, want an error", rewritten)
			}
		})
	}
}

// TestRewriteCreateBodyAllowsOwnContainersNetwork checks that a container can join the network of
// another container in the same namespace.
func TestRewriteCreateBodyAllowsOwnContainersNetwork(t *testing.T) {
	proxy, _, _ := newProxy(t)

	if _, err := proxy.rewriteCreateBody(
		[]byte(`{"HostConfig":{"NetworkMode":"container:mine"}}`),
	); err != nil {
		t.Error(err)
	}
}

// TestRewriteCreateBodyLabels checks that every container is labelled with its namespace, keeping
// the request's other labels and overriding a label that names another namespace.
func TestRewriteCreateBodyLabels(t *testing.T) {
	tests := []struct {
		name string
		body string
		want map[string]string
	}{
		{"no labels", `{"Image":"postgres"}`, map[string]string{Label: "a"}},
		{"null labels", `{"Labels":null}`, map[string]string{Label: "a"}},
		{"another label", `{"Labels":{"app":"db"}}`, map[string]string{Label: "a", "app": "db"}},
		{
			"another namespace's label",
			`{"Labels":{"app":"db","network-namespace.name":"b"}}`,
			map[string]string{Label: "a", "app": "db"},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			proxy, _, _ := newProxy(t)

			var got map[string]string
			rewrite(t, proxy, test.body, "Labels", &got)

			if !maps.Equal(got, test.want) {
				t.Errorf("%s: labels %v, want %v", test.body, got, test.want)
			}
		})
	}
}

// TestRewriteCreateBodyKeepsOtherFields checks that the rewrite changes only the ports and labels.
func TestRewriteCreateBodyKeepsOtherFields(t *testing.T) {
	body := `{"Image":"postgres","Env":["A=1"],"Unknown":{"x":[1,2]},
		"HostConfig":{"Memory":5,"Future":true,
		"PortBindings":{"5432/tcp":[{"HostIp":"","HostPort":"5432"}]}}}`

	proxy, _, _ := newProxy(t)

	rewritten, err := proxy.rewriteCreateBody([]byte(body))
	if err != nil {
		t.Fatal(err)
	}

	var got, want map[string]any
	if err := json.Unmarshal(rewritten, &got); err != nil {
		t.Fatal(err)
	}

	if err := json.Unmarshal([]byte(body), &want); err != nil {
		t.Fatal(err)
	}

	want["Labels"] = map[string]any{Label: "a"}
	want["HostConfig"].(map[string]any)["PortBindings"] = map[string]any{
		"5432/tcp": []any{map[string]any{"HostIp": "127.0.0.2", "HostPort": "5432"}},
	}

	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

// rewrite rewrites a create request's `body` with `proxy`, and decodes the result's `key` into
// `v`.
func rewrite(t *testing.T, proxy *Proxy, body, key string, v any) {
	t.Helper()

	rewritten, err := proxy.rewriteCreateBody([]byte(body))
	if err != nil {
		t.Fatal(err)
	}

	var create map[string]json.RawMessage
	if err := json.Unmarshal(rewritten, &create); err != nil {
		t.Fatal(err)
	}

	raw := member(create, key)
	if err := json.Unmarshal(raw, v); err != nil {
		t.Fatal(err)
	}
}

// TestRewriteCreateBodyLabelsVolumeMounts checks that a container's mounts of type volume label the
// volumes they create, and that other mounts are left as they are.
func TestRewriteCreateBodyLabelsVolumeMounts(t *testing.T) {
	proxy, _, _ := newProxy(t)

	body := `{"HostConfig":{"Mounts":[
		{"Type":"volume","Source":"data","Target":"/data","VolumeOptions":{"Labels":{"x":"y"}}},
		{"Type":"volume","Target":"/cache"},
		{"Type":"bind","Source":"/src","Target":"/src"}]}}`

	var host struct {
		Mounts []struct {
			Type          string
			VolumeOptions *struct{ Labels map[string]string }
		}
	}

	rewrite(t, proxy, body, "HostConfig", &host)

	want := []map[string]string{{"x": "y", Label: "a"}, {Label: "a"}, nil}

	for i, mount := range host.Mounts {
		var got map[string]string
		if mount.VolumeOptions != nil {
			got = mount.VolumeOptions.Labels
		}

		if !maps.Equal(got, want[i]) {
			t.Errorf("mount %d (%s): labels %v, want %v", i, mount.Type, got, want[i])
		}
	}
}

// TestNamedVolumes checks which binds of a container create request are named volumes.
func TestNamedVolumes(t *testing.T) {
	tests := []struct {
		name  string
		binds string
		want  []string
	}{
		{name: "named", binds: `["pgdata:/var/lib/postgresql/data"]`, want: []string{"pgdata"}},
		{name: "with-mode", binds: `["cache:/cache:ro"]`, want: []string{"cache"}},
		{name: "host-paths", binds: `["/src:/src","./app:/app","~/x:/x"]`, want: nil},
		{name: "none", binds: `null`, want: nil},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			body := `{"HostConfig":{"Binds":` + test.binds + `}}`
			if got := namedVolumes([]byte(body)); !slices.Equal(got, test.want) {
				t.Errorf("namedVolumes = %q, want %q", got, test.want)
			}
		})
	}
}

// TestCreateLabelsNamedVolumes checks that a container create that mounts a named volume creates
// it labelled first, so that Docker doesn't create it unlabelled.
func TestCreateLabelsNamedVolumes(t *testing.T) {
	proxy, docker, _ := newProxy(t)
	address := startProxy(t, proxy)

	body := `{"Image":"postgres","HostConfig":{"Binds":["pgdata:/var/lib/postgresql/data"]}}`

	response, err := http.Post("http://"+address+"/containers/create", "application/json",
		strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}

	response.Body.Close()

	requests := docker.passed()
	volume := `POST /volumes/create {"Labels":{"network-namespace.name":"a"},"Name":"pgdata.a"}`

	if len(requests) != 2 || !strings.HasPrefix(requests[0], volume) ||
		!strings.HasPrefix(requests[1], "POST /containers/create") {
		t.Errorf("passed %q, want the volume created labelled, then the container", requests)
	}
}

// TestDecodeMember checks that decodeMember decodes a key's value, leaves the value as it is if the
// key is missing or null, and names the key when its value doesn't decode.
func TestDecodeMember(t *testing.T) {
	tests := []struct {
		name    string
		object  string
		want    string
		wantErr bool
	}{
		{name: "a value", object: `{"Mode":"bridge"}`, want: "bridge"},
		{name: "a missing key", object: `{}`, want: "unchanged"},
		{name: "null", object: `{"Mode":null}`, want: "unchanged"},
		{name: "a value of another type", object: `{"Mode":1}`, want: "unchanged", wantErr: true},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			var object map[string]json.RawMessage
			if err := json.Unmarshal([]byte(test.object), &object); err != nil {
				t.Fatal(err)
			}

			got := "unchanged"

			err := decodeMember(object, "Mode", &got)
			if (err != nil) != test.wantErr || got != test.want {
				t.Errorf("got %q, %v; want %q, error %t", got, err, test.want, test.wantErr)
			}

			if err != nil && !strings.Contains(err.Error(), "Mode") {
				t.Errorf("error %q doesn't name the key", err)
			}
		})
	}
}

// TestStartSyncs checks that a proxy forwards the TCP ports of the namespace's running containers
// when it starts, and closes the forwards of containers that stopped.
func TestStartSyncs(t *testing.T) {
	proxy, _, outbound := newProxy(t)
	outbound.ports[9000] = fakeForward{Port: 9000, Owner: "stopped"}
	outbound.ports[8080] = fakeForward{Port: 8080, Owner: "mine"}

	startProxy(t, proxy)

	want := []fakeForward{
		{Port: 8080, Target: netip.MustParseAddrPort("127.0.0.2:8080"), Owner: "mine"},
	}
	synced := func() bool { return slices.Equal(outbound.forwards(), want) }

	if !eventually(synced, 5*time.Second) {
		t.Errorf("got forwards %v, want %v", outbound.forwards(), want)
	}
}

// TestRemove checks that Remove removes the namespace's containers with their anonymous volumes,
// then its volumes, then its networks, asking the daemon only for the namespace's own.
func TestRemove(t *testing.T) {
	tests := []struct {
		name string
		list map[string]string
		want []string
	}{
		{
			name: "everything",
			list: map[string]string{
				"/containers/json": `[{"Id":"c1"},{"Id":"c2"}]`,
				"/volumes":         `{"Volumes":[{"Name":"app_pgdata"}],"Warnings":null}`,
				"/networks":        `[{"Id":"n1"}]`,
			},
			want: []string{
				"/containers/c1 force=1&v=1",
				"/containers/c2 force=1&v=1",
				"/volumes/app_pgdata ",
				"/networks/n1 ",
			},
		},
		{
			name: "nothing",
			list: map[string]string{
				"/containers/json": `[]`,
				"/volumes":         `{"Volumes":null}`,
				"/networks":        `[]`,
			},
			want: nil,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			var (
				mu      sync.Mutex
				removed []string
			)

			docker := func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodDelete {
					mu.Lock()

					removed = append(removed, r.URL.Path+" "+r.URL.RawQuery)
					mu.Unlock()

					w.WriteHeader(http.StatusNoContent)

					return
				}

				if !strings.Contains(r.URL.Query().Get("filters"), Label+"=a") {
					http.Error(w, "unfiltered list", http.StatusBadRequest)
					return
				}

				_, _ = w.Write([]byte(test.list[r.URL.Path]))
			}

			server := httptest.NewServer(http.HandlerFunc(docker))
			t.Cleanup(server.Close)

			proxy, err := New("a", netip.Addr{}, "tcp://"+server.Listener.Addr().String(), nil)
			if err != nil {
				t.Fatal(err)
			}

			proxy.Remove()

			if !slices.Equal(removed, test.want) {
				t.Errorf("removed %q, want %q", removed, test.want)
			}
		})
	}
}

// TestTunnelPassesOnlyUpgrades checks that a request on a connection whose upgrade the daemon
// refused still goes through the proxy, rather than straight to the daemon.
func TestTunnelPassesOnlyUpgrades(t *testing.T) {
	proxy, docker, _ := newProxy(t)
	address := startProxy(t, proxy)

	conn, err := net.Dial("tcp", address)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()

	create := `{"HostConfig":{"PortBindings":{"80/tcp":[{"HostIp":"10.0.0.5"}]}}}`
	_, _ = fmt.Fprintf(conn,
		"POST /containers/gone/attach HTTP/1.1\r\nHost: docker\r\nConnection: Upgrade\r\n"+
			"Upgrade: tcp\r\nContent-Length: 0\r\n\r\n"+
			"POST /containers/create HTTP/1.1\r\nHost: docker\r\n"+
			"Content-Type: application/json\r\nContent-Length: %d\r\n\r\n%s",
		len(create), create)

	reader := bufio.NewReader(conn)
	for _, want := range []int{http.StatusNotFound, http.StatusBadRequest} {
		_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))

		response, err := http.ReadResponse(reader, nil)
		if err != nil {
			t.Fatal(err)
		}

		_, _ = io.Copy(io.Discard, response.Body)
		response.Body.Close()

		if response.StatusCode != want {
			t.Errorf("got %d, want %d", response.StatusCode, want)
		}
	}

	if passed := docker.passed(); len(passed) != 0 {
		t.Errorf("the daemon got %q", passed)
	}
}

// TestRewriteRequestLimitsTheBody checks that a body the proxy rewrites is read only up to
// maxBody, so a command inside can't make it hold one of any size.
func TestRewriteRequestLimitsTheBody(t *testing.T) {
	tests := []struct {
		name    string
		size    int
		wantErr bool
	}{
		{name: "a body of maxBody", size: maxBody},
		{name: "a body over maxBody", size: maxBody + 1, wantErr: true},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			body := strings.NewReader(strings.Repeat("x", test.size))
			request := httptest.NewRequest(http.MethodPost, "/containers/create", body)

			err := rewriteRequest(request, func(body []byte) ([]byte, error) { return body, nil })
			if (err != nil) != test.wantErr {
				t.Errorf("rewriteRequest: %v, want an error: %t", err, test.wantErr)
			}
		})
	}
}

// TestSilentConnectionEnds checks that the proxy closes a connection that sends no request within
// requestTimeout, whether it never sent one or has sent one already, so a command inside can't
// hold connections open forever.
func TestSilentConnectionEnds(t *testing.T) {
	defer func(timeout time.Duration) { requestTimeout = timeout }(requestTimeout)

	requestTimeout = 100 * time.Millisecond

	tests := []struct {
		name string

		// requests are sent before the connection falls silent.
		requests int
	}{
		{name: "before a request", requests: 0},
		{name: "after a request", requests: 1},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			proxy, _, _ := newProxy(t)
			address := startProxy(t, proxy)

			conn, err := net.Dial("tcp", address)
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()

			_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))

			reader := bufio.NewReader(conn)
			for range test.requests {
				readResponse(t, conn, reader)
			}

			_, err = io.Copy(io.Discard, reader)
			if timeout, ok := errors.AsType[net.Error](err); ok && timeout.Timeout() {
				t.Errorf("the connection didn't end: %v", err)
			}
		})
	}
}

// readResponse sends a request the proxy passes to Docker on `conn`, and reads its response from
// `reader`.
func readResponse(t *testing.T, conn net.Conn, reader *bufio.Reader) {
	t.Helper()

	_, _ = io.WriteString(conn, "GET /containers/json HTTP/1.1\r\nHost: docker\r\n\r\n")

	response, err := http.ReadResponse(reader, nil)
	if err != nil {
		t.Fatal(err)
	}

	_, _ = io.Copy(io.Discard, response.Body)
	response.Body.Close()
}

// TestDiscardClosesConnections checks that Discard closes the connections to the Docker daemon a
// proxy that never started left open, as when a change to the route to Docker fails after listing
// the namespace's objects.
func TestDiscardClosesConnections(t *testing.T) {
	var open atomic.Int32

	answer := func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "[]") }

	server := httptest.NewUnstartedServer(http.HandlerFunc(answer))
	server.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		switch state {
		case http.StateNew:
			open.Add(1)
		case http.StateClosed, http.StateHijacked:
			open.Add(-1)
		}
	}
	server.Start()
	t.Cleanup(server.Close)

	proxy, err := New("a", netip.Addr{}, "tcp://"+server.Listener.Addr().String(), nil)
	if err != nil {
		t.Fatal(err)
	}

	proxy.Objects()
	proxy.Discard()

	deadline := time.Now().Add(5 * time.Second)
	for open.Load() != 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}

	if n := open.Load(); n != 0 {
		t.Errorf("%d connections to the daemon open after Discard, want 0", n)
	}
}
