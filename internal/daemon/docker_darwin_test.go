package daemon

import (
	"net/netip"
	"slices"
	"testing"

	"github.com/orianna-ai/network-namespace/internal/api"
)

// TestPublishedPorts checks the ports get lists for the containers' published ports: each once,
// in order, and not those of a container removed.
func TestPublishedPorts(t *testing.T) {
	tests := []struct {
		name   string
		add    map[string][]uint16
		remove string
		want   []uint16
	}{
		{name: "none", want: nil},
		{
			name: "two containers",
			add:  map[string][]uint16{"db": {5432}, "web": {8080, 3000}},
			want: []uint16{3000, 5432, 8080},
		},
		{
			name: "one port twice",
			add:  map[string][]uint16{"a": {80}, "b": {80}},
			want: []uint16{80},
		},
		{
			name:   "a container removed",
			add:    map[string][]uint16{"db": {5432}, "web": {8080}},
			remove: "db",
			want:   []uint16{8080},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			var published publishedPorts

			for owner, ports := range test.add {
				for _, port := range ports {
					_ = published.Add(port, netip.AddrPort{}, owner)
				}
			}

			published.RemoveOwner(test.remove)

			if got := published.List(); !slices.Equal(got, test.want) {
				t.Errorf("List = %v, want %v", got, test.want)
			}
		})
	}
}

// TestSetDockerRefusesAnotherIP checks that a route to Docker naming an external IP other than the
// namespace's own alias is refused, as localhost inside reaches only that one.
func TestSetDockerRefusesAnotherIP(t *testing.T) {
	d := &Daemon{ip: netip.MustParseAddr("127.0.0.2"), published: &publishedPorts{}}

	route := &api.ToDocker{ExternalIP: "127.0.0.3", DockerHost: "unix:///var/run/docker.sock"}
	if err := d.setDocker(route); err == nil {
		d.closeDocker()
		t.Error("a route to Docker on another namespace's IP was taken")
	}
}
