package api

import (
	"reflect"
	"testing"
)

func TestParsePortMapping(t *testing.T) {
	tests := []struct {
		s    string
		want Port
		err  bool
	}{
		{s: "3000", want: Port{ExternalPort: 3000, InternalPort: 3000}},
		{s: "0:3000", want: Port{InternalPort: 3000}},
		{s: "127.0.0.1:32001:3000", want: Port{ExternalIP: "127.0.0.1", ExternalPort: 32001, InternalPort: 3000}},
		{s: "32001:0", err: true},
		{s: "a:b:c:d", err: true},
		{s: "web", err: true},
	}

	for _, test := range tests {
		got, err := ParsePort(test.s)
		if (err != nil) != test.err || got != test.want {
			t.Errorf("ParsePort(%q) = %+v, %v; want %+v, error %v", test.s, got, err, test.want, test.err)
		}
	}
}

func TestEgress(t *testing.T) {
	spec := Spec{}

	for _, s := range []string{"internet", "host:15432:5432", "host:15432:5432"} {
		rule, err := ParseEgressRule(s)
		if err != nil {
			t.Fatal(err)
		}

		spec.AddEgressRule(rule)
	}

	want := []EgressRule{
		{To: []Peer{{Internet: &InternetPeer{}}}},
		{To: []Peer{{Host: &HostPeer{}}}, Ports: []Port{{InternalPort: 5432, ExternalPort: 15432}}},
	}
	if !reflect.DeepEqual(spec.EgressRules, want) {
		t.Fatalf("allowed %+v; want %+v", spec.EgressRules, want)
	}

	if err := spec.Validate(); err != nil {
		t.Fatal(err)
	}

	spec.RemoveEgressTo(Host)
	if spec.HasEgressTo(Host) || !spec.HasEgressTo(Internet) {
		t.Fatalf("after denying host: %+v", spec.EgressRules)
	}

	spec.EgressRules = []EgressRule{{To: []Peer{{Internet: &InternetPeer{}}}, Ports: []Port{{InternalPort: 443, ExternalPort: 8443}}}}
	if spec.Validate() == nil {
		t.Fatal("an internet rule mapping a port to another validated")
	}

	if _, err := ParseEgressRule("everywhere"); err == nil {
		t.Fatal("parsed egress to everywhere")
	}
}

func TestDockerPeer(t *testing.T) {
	rule, err := ParseEgressRule("docker=127.0.0.2")
	if err != nil {
		t.Fatal(err)
	}

	spec := Spec{EgressRules: []EgressRule{rule}}.WithDefaults()
	if err := spec.Validate(); err != nil {
		t.Fatal(err)
	}

	peer, port := spec.DockerPeer()
	if peer == nil || peer.Address != "127.0.0.2" || peer.Upstream != DefaultDockerUpstream || port != DefaultDockerPort {
		t.Fatalf("DockerPeer() = %+v, %d", peer, port)
	}

	withOthers := Spec{EgressRules: []EgressRule{{To: append(rule.To, Peer{Host: &HostPeer{}})}}}
	if withOthers.Validate() == nil {
		t.Error("a docker peer with another peer in its rule validated")
	}

	twice := Spec{EgressRules: []EgressRule{rule, rule}}
	if twice.Validate() == nil {
		t.Error("two docker rules validated")
	}

	if _, err := ParseEgressRule("docker"); err == nil {
		t.Error("parsed docker without an address")
	}
}
