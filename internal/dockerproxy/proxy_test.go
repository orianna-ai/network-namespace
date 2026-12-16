package dockerproxy

import (
	"encoding/json"
	"reflect"
	"testing"
)

func TestRewritePortBindings(t *testing.T) {
	imagePorts := func(image string) []string {
		if image == "nginx" {
			return []string{"80/tcp"}
		}

		return nil
	}

	tests := []struct {
		name string
		body string
		want map[string][]map[string]string
	}{
		{
			name: "wildcard, loopback and empty addresses move to the namespace's address",
			body: `{"Image":"postgres","HostConfig":{"PortBindings":{
				"5432/tcp":[{"HostIp":"","HostPort":"5432"}],
				"6432/tcp":[
					{"HostIp":"0.0.0.0","HostPort":"6432"},
					{"HostIp":"::","HostPort":"6432"}],
				"7432/tcp":[{"HostIp":"127.0.0.1","HostPort":"7432"}]}}}`,
			want: map[string][]map[string]string{
				"5432/tcp": {{"HostIp": "198.18.48.16", "HostPort": "5432"}},
				"6432/tcp": {
					{"HostIp": "198.18.48.16", "HostPort": "6432"},
					{"HostIp": "198.18.48.16", "HostPort": "6432"},
				},
				"7432/tcp": {{"HostIp": "198.18.48.16", "HostPort": "7432"}},
			},
		},
		{
			name: "another specific address is kept",
			body: `{"HostConfig":{"PortBindings":{
				"80/tcp":[{"HostIp":"10.0.0.5","HostPort":"8080"}]}}}`,
			want: map[string][]map[string]string{
				"80/tcp": {{"HostIp": "10.0.0.5", "HostPort": "8080"}},
			},
		},
		{
			name: "-P binds the image's and the request's exposed ports",
			body: `{"Image":"nginx","ExposedPorts":{"9000/tcp":{}},
				"HostConfig":{"PublishAllPorts":true}}`,
			want: map[string][]map[string]string{
				"80/tcp":   {{"HostIp": "198.18.48.16", "HostPort": ""}},
				"9000/tcp": {{"HostIp": "198.18.48.16", "HostPort": ""}},
			},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			rewritten, err := rewritePortBindings([]byte(test.body), "198.18.48.16", imagePorts)
			if err != nil {
				t.Fatal(err)
			}

			var got struct {
				HostConfig struct {
					PortBindings map[string][]map[string]string
				}
			}
			if err := json.Unmarshal(rewritten, &got); err != nil {
				t.Fatal(err)
			}

			if !reflect.DeepEqual(got.HostConfig.PortBindings, test.want) {
				t.Errorf("got %v, want %v", got.HostConfig.PortBindings, test.want)
			}
		})
	}
}

func TestRewritePortBindingsKeepsOtherFields(t *testing.T) {
	body := `{"Image":"postgres","Env":["A=1"],"Unknown":{"x":[1,2]},
		"HostConfig":{"Memory":5,"Future":true,
		"PortBindings":{"5432/tcp":[{"HostIp":"","HostPort":"5432"}]}}}`

	rewritten, err := rewritePortBindings([]byte(body), "198.18.48.16", nil)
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

	want["HostConfig"].(map[string]any)["PortBindings"] = map[string]any{
		"5432/tcp": []any{map[string]any{"HostIp": "198.18.48.16", "HostPort": "5432"}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

func TestRewritePortBindingsLeavesSharedNetworksAlone(t *testing.T) {
	for _, mode := range []string{"host", "container:db"} {
		body := `{"HostConfig":{"NetworkMode":"` + mode + `",` +
			`"PortBindings":{"80/tcp":[{"HostPort":"80"}]}}}`

		rewritten, err := rewritePortBindings([]byte(body), "198.18.48.16", nil)
		if err != nil {
			t.Fatal(err)
		}

		if string(rewritten) != body {
			t.Errorf("%s: got %s", mode, rewritten)
		}
	}
}
