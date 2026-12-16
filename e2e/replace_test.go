//go:build linux

package e2e

import (
	"slices"
	"strings"
	"testing"
)

// TestReplace checks that replace creates a namespace that isn't running, makes a running one
// exactly what the file says, and refuses a change to its subnet or another namespace's file.
func TestReplace(t *testing.T) {
	c := newCLI(t)

	t.Cleanup(func() { _ = c.command("delete", "replaced").Run() })

	tests := []struct {
		name  string
		stdin string
		code  int
		want  []string
	}{
		{
			"creating",
			`{"routes": {"db": {"to_host": {"internal_port": 5432}}}}`,
			0,
			[]string{"to_host"},
		},
		{
			"replacing",
			`{"name": "replaced", "routes": {"web": {"to_internet": {}}}}`,
			0,
			[]string{"to_internet"},
		},
		{"another subnet", `{"routes": {}, "subnet": "10.8.0.0/24"}`, 125, nil},
		{"another name", `{"name": "other", "routes": {}}`, 125, nil},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			command := c.with(t).command("replace", "replaced", "-f", "-")
			command.Stdin = strings.NewReader(test.stdin)

			out, _ := command.Output()
			if code := command.ProcessState.ExitCode(); code != test.code {
				t.Fatalf("exited %d, want %d: %s", code, test.code, out)
			}

			if test.code != 0 {
				return
			}

			for _, kind := range []string{"to_host", "to_internet"} {
				got, want := strings.Contains(string(out), kind), slices.Contains(test.want, kind)
				if got != want {
					t.Errorf("%s in %s is %v, want %v", kind, out, got, want)
				}
			}
		})
	}
}
