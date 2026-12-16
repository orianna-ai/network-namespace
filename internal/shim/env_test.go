package shim

import (
	"net/netip"
	"slices"
	"testing"
)

// TestEnv checks that Env sets every variable the library reads, in place of any the environment
// had, and keeps the rest of the environment as it was.
func TestEnv(t *testing.T) {
	namespace := Namespace{
		Name:       "web",
		LoopbackIP: netip.MustParseAddr("127.0.0.2"),
		Dir:        "/root/namespace/web",
	}

	ours := []string{
		"DYLD_INSERT_LIBRARIES=/lib.dylib",
		"NETWORK_NAMESPACE=web",
		"NETWORK_NAMESPACE_LOOPBACK_IP=127.0.0.2",
		"NETWORK_NAMESPACE_DIR=/root/namespace/web",
		"NETWORK_NAMESPACE_SHIM_PATH=/lib.dylib",
	}

	tests := []struct {
		name string
		env  []string
		want []string
	}{
		{name: "empty", env: nil, want: ours},
		{
			name: "others kept",
			env:  []string{"HOME=/home/me", "PATH=/bin"},
			want: append([]string{"HOME=/home/me", "PATH=/bin"}, ours...),
		},
		{
			name: "ours replaced",
			env:  []string{"NETWORK_NAMESPACE=old", "DYLD_INSERT_LIBRARIES=/other.dylib", "A=1"},
			want: append([]string{"A=1"}, ours...),
		},
		{
			name: "a longer name kept",
			env:  []string{"NETWORK_NAMESPACE_OTHER=1"},
			want: append([]string{"NETWORK_NAMESPACE_OTHER=1"}, ours...),
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := Env(test.env, namespace, "/lib.dylib"); !slices.Equal(got, test.want) {
				t.Errorf("Env(%q) = %q, want %q", test.env, got, test.want)
			}
		})
	}
}
