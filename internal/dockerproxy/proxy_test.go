//go:build linux

package dockerproxy

import (
	"bufio"
	"cmp"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"slices"
	"strings"
	"sync"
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

			var timeout net.Error

			_, err = io.Copy(io.Discard, io.MultiReader(response.Body, reader))
			if errors.As(err, &timeout) && timeout.Timeout() {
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
