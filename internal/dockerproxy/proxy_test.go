package dockerproxy

import (
	"bufio"
	"encoding/json"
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
	"testing"
	"time"

	"github.com/orianna-ai/network-namespace/internal/tcpproxy"
)

// TestRewriteBody checks that published ports are pinned to the namespace's Docker address.
func TestRewriteBody(t *testing.T) {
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
		{
			name: "keys match regardless of case, as Docker matches them",
			body: `{"hostconfig":{"portbindings":{
				"80/tcp":[{"hostip":"0.0.0.0","hostport":"80"}]}}}`,
			want: map[string][]map[string]string{
				"80/tcp": {{"HostIp": "127.0.0.2", "HostPort": "80"}},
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

// TestRewriteBodyRefuses checks that a create request that could reach past the namespace, or
// that the proxy can't read unambiguously, is refused.
func TestRewriteBodyRefuses(t *testing.T) {
	tests := []struct {
		name string
		body string
	}{
		{
			"a non-local address",
			`{"HostConfig":{"PortBindings":{
			"80/tcp":[{"HostIp":"10.0.0.5","HostPort":"80"}]}}}`,
		},
		{
			"a non-local IPv6 address",
			`{"HostConfig":{"PortBindings":{
			"80/tcp":[{"HostIp":"2001:db8::1","HostPort":"80"}]}}}`,
		},
		{
			"an address that doesn't parse",
			`{"HostConfig":{"PortBindings":{
			"80/tcp":[{"HostIp":"localhost","HostPort":"80"}]}}}`,
		},
		{"the host's network", `{"HostConfig":{"NetworkMode":"host"}}`},
		{"the host's network, upcase", `{"HostConfig":{"NetworkMode":"HOST"}}`},
		{
			"another namespace's container's network",
			`{"HostConfig":{"NetworkMode":"container:theirs"}}`,
		},
		{"the host's container's network", `{"HostConfig":{"NetworkMode":"container:hosts"}}`},
		{"a missing container's network", `{"HostConfig":{"NetworkMode":"container:gone"}}`},
		{"HostConfig twice, in another case", `{"HostConfig":{},"hostconfig":{}}`},
		{"HostConfig twice", `{"HostConfig":{},"HostConfig":{}}`},
		{
			"PortBindings twice",
			`{"HostConfig":{"PortBindings":{},
			"portBindings":{"80/tcp":[{"HostPort":"80"}]}}}`,
		},
		{
			"HostIp twice",
			`{"HostConfig":{"PortBindings":{
			"80/tcp":[{"HostIp":"","hostip":"10.0.0.5","HostPort":"80"}]}}}`,
		},
		{"not an object", `[]`},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			proxy, _, _ := newProxy(t)

			if rewritten, err := proxy.rewriteBody([]byte(test.body)); err == nil {
				t.Errorf("got %s, want an error", rewritten)
			}
		})
	}
}

// TestRewriteBodyAllowsOwnContainersNetwork checks that a container can join the network of
// another container in the same namespace.
func TestRewriteBodyAllowsOwnContainersNetwork(t *testing.T) {
	proxy, _, _ := newProxy(t)

	if _, err := proxy.rewriteBody(
		[]byte(`{"HostConfig":{"NetworkMode":"container:mine"}}`),
	); err != nil {
		t.Error(err)
	}
}

// TestRewriteBodyLabels checks that every container is labelled with its namespace, keeping the
// request's other labels and overriding a label that names another namespace.
func TestRewriteBodyLabels(t *testing.T) {
	tests := []struct {
		name string
		body string
		want map[string]string
	}{
		{"no labels", `{"Image":"postgres"}`, map[string]string{Label: "a"}},
		{"null labels", `{"Labels":null}`, map[string]string{Label: "a"}},
		{"another label", `{"Labels":{"app":"db"}}`, map[string]string{Label: "a", "app": "db"}},
		{
			"labels in another case",
			`{"labels":{"app":"db"}}`,
			map[string]string{Label: "a", "app": "db"},
		},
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

// TestRewriteBodyKeepsOtherFields checks that the rewrite changes only the ports and labels.
func TestRewriteBodyKeepsOtherFields(t *testing.T) {
	body := `{"Image":"postgres","Env":["A=1"],"Unknown":{"x":[1,2]},
		"HostConfig":{"Memory":5,"Future":true,
		"PortBindings":{"5432/tcp":[{"HostIp":"","HostPort":"5432"}]}}}`

	proxy, _, _ := newProxy(t)

	rewritten, err := proxy.rewriteBody([]byte(body))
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

// TestRefusals checks that requests the proxy refuses never reach the daemon.
func TestRefusals(t *testing.T) {
	proxy, docker, _ := newProxy(t)
	address := startProxy(t, proxy)

	tests := []struct {
		name   string
		path   string
		body   string
		status int
	}{
		{"a swarm init", "/swarm/init", `{}`, http.StatusForbidden},
		{"a swarm join", "/v1.47/swarm/join", `{}`, http.StatusForbidden},
		{"a service create", "/services/create", `{}`, http.StatusForbidden},
		{"a service update", "/v1.47/services/web/update", `{}`, http.StatusForbidden},
		{"a path that isn't clean", "//v1.47/./services/create", `{}`, http.StatusForbidden},
		{
			"a non-local address",
			"/v1.47/containers/create",
			`{"HostConfig":{"PortBindings":{"80/tcp":[{"HostIp":"10.0.0.5"}]}}}`,
			http.StatusBadRequest,
		},
		{
			"the host's network",
			"/containers/create",
			`{"HostConfig":{"NetworkMode":"host"}}`,
			http.StatusBadRequest,
		},
		{"a swarm leave", "/v1.47/swarm/leave", `{}`, http.StatusCreated},
		{"a container create", "/v1.47/containers/create", `{}`, http.StatusCreated},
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

	if passed := docker.passed(); len(passed) != 2 {
		t.Errorf("the daemon got %q, want only the allowed requests", passed)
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
		{"the host's network", "networkmode=host", tar, "tar", true},
		{"the host's network, upcase", "networkmode=HOST", "", "", true},
		{"the host's network, second", "networkmode=default&networkmode=host", "", "", true},
		{"the host's network, in a form body", "remote=git", form, "networkmode=host", true},
		{"another namespace's container's network", "networkmode=container:theirs", "", "", true},
		{"a missing container's network", "networkmode=container:gone", "", "", true},
		{"the default network", "networkmode=default", tar, "tar", false},
		{"no network mode", "", tar, "tar", false},
		{"its own container's network", "networkmode=container:mine", "", "", false},
		{"a form body without a network mode", "", form, "remote=git", false},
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

// TestStartSyncs checks that a proxy forwards the TCP ports of the namespace's running containers
// when it starts, and closes the forwards of containers that stopped.
func TestStartSyncs(t *testing.T) {
	proxy, _, outbound := newProxy(t)
	outbound.ports[9000] = tcpproxy.OutboundPort{Port: 9000, Owner: "stopped"}
	outbound.ports[8080] = tcpproxy.OutboundPort{Port: 8080, Owner: "mine"}

	startProxy(t, proxy)

	want := []tcpproxy.OutboundPort{{Port: 8080, Target: "127.0.0.2:8080", Owner: "mine"}}
	synced := func() bool { return slices.Equal(outbound.List(), want) }

	if !eventually(synced, 5*time.Second) {
		t.Errorf("got forwards %v, want %v", outbound.List(), want)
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
	ports map[uint16]tcpproxy.OutboundPort
}

func (f *fakeOutbound) Add(
	port uint16,
	target netip.AddrPort,
	owner string,
) (tcpproxy.OutboundPort, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	forward := tcpproxy.OutboundPort{Port: port, Target: target.String(), Owner: owner}
	f.ports[port] = forward

	return forward, nil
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

func (f *fakeOutbound) List() []tcpproxy.OutboundPort {
	f.mu.Lock()
	defer f.mu.Unlock()

	var ports []tcpproxy.OutboundPort
	for _, forward := range f.ports {
		ports = append(ports, forward)
	}

	slices.SortFunc(ports, func(a, b tcpproxy.OutboundPort) int { return int(a.Port - b.Port) })

	return ports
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

	outbound := &fakeOutbound{ports: map[uint16]tcpproxy.OutboundPort{}}
	proxy := &Proxy{
		Name:     "a",
		Address:  netip.MustParseAddr("127.0.0.2"),
		Upstream: server.Listener.Addr().String(),
		Outbound: outbound,
		ctx:      t.Context(),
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

// rewrite rewrites a create request's `body` with `proxy`, and decodes the result's `key` into
// `v`.
func rewrite(t *testing.T, proxy *Proxy, body, key string, v any) {
	t.Helper()

	rewritten, err := proxy.rewriteBody([]byte(body))
	if err != nil {
		t.Fatal(err)
	}

	var create map[string]json.RawMessage
	if err := json.Unmarshal(rewritten, &create); err != nil {
		t.Fatal(err)
	}

	_, raw := member(create, key)
	if err := json.Unmarshal(raw, v); err != nil {
		t.Fatal(err)
	}
}

// TestStartWithAnUpstreamThatIsNoURL checks that a proxy whose upstream can't be in a URL stops
// watching events, instead of panicking.
func TestStartWithAnUpstreamThatIsNoURL(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}

	proxy := &Proxy{Name: "a", Address: netip.MustParseAddr("127.0.0.2"), Upstream: "a b:1"}
	proxy.Start(listener)
	proxy.watching.Wait()
	proxy.Close()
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

// TestRewriteBodyLabelsVolumeMounts checks that a container's mounts of type volume label the
// volumes they create, and that other mounts are left as they are.
func TestRewriteBodyLabelsVolumeMounts(t *testing.T) {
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
	volume := `POST /volumes/create {"Labels":{"network-namespace.name":"a"},"Name":"pgdata"}`

	if len(requests) != 2 || !strings.HasPrefix(requests[0], volume) ||
		!strings.HasPrefix(requests[1], "POST /containers/create") {
		t.Errorf("passed %q, want the volume created labelled, then the container", requests)
	}
}
