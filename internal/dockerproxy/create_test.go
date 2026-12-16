//go:build linux

package dockerproxy

import (
	"encoding/json"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
)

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
	volume := `POST /volumes/create {"Labels":{"network-namespace.name":"a"},"Name":"pgdata"}`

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
