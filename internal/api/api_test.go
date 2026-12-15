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

		spec.AllowEgress(rule)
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

	spec.DenyEgress(Host)
	if spec.AllowsEgress(Host) || !spec.AllowsEgress(Internet) {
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
