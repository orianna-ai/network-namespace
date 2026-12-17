//go:build linux

package client

import (
	"os"
	"strings"
	"testing"
)

func TestWaitForStart(t *testing.T) {
	tests := []struct {
		name    string
		written string
		wantErr string
	}{
		{name: "started", written: ""},
		{
			name:    "failed",
			written: "open /dev/net/tun: permission denied\n",
			wantErr: "web failed to start: open /dev/net/tun: permission denied",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			reader, writer, err := os.Pipe()
			if err != nil {
				t.Fatal(err)
			}

			status := readStatus(reader)

			_, _ = writer.WriteString(test.written)
			writer.Close()

			err = waitForStart("web", nil, status, "/log")
			if got := errorString(err); got != test.wantErr {
				t.Errorf("waitForStart = %q, want %q", got, test.wantErr)
			}
		})
	}
}

// errorString is `err`'s message, or "" if it's nil.
func errorString(err error) string {
	if err == nil {
		return ""
	}

	return strings.TrimSpace(err.Error())
}
