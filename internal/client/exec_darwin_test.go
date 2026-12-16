package client

import (
	"fmt"
	"io/fs"
	"os/exec"
	"syscall"
	"testing"

	"github.com/orianna-ai/network-namespace/internal/api"
)

// TestStartError checks the code exec exits with for each reason a command doesn't start.
func TestStartError(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want int
	}{
		{name: "not on PATH", err: exec.ErrNotFound, want: api.ExitNotFound},
		{name: "no such file", err: fs.ErrNotExist, want: api.ExitNotFound},
		{name: "not executable", err: fmt.Errorf("x: %w", fs.ErrPermission),
			want: api.ExitCannotRun},
		{name: "not a program", err: syscall.ENOEXEC, want: api.ExitCannotRun},
		{name: "a folder", err: syscall.EISDIR, want: api.ExitCannotRun},
		{name: "anything else", err: syscall.E2BIG, want: api.ExitFailure},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := startError(test.err).Code; got != test.want {
				t.Errorf("startError(%v) = %d, want %d", test.err, got, test.want)
			}
		})
	}
}
