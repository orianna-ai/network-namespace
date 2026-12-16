//go:build linux

package seqpacket

import (
	"errors"
	"net"
	"os"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

// socketPair is a connected pair of SOCK_SEQPACKET sockets, closed when the test ends.
func socketPair(t *testing.T) (a, b int) {
	t.Helper()

	fds, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_SEQPACKET|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		unix.Close(fds[0])
		unix.Close(fds[1])
	})

	return fds[0], fds[1]
}

// TestSendAndReceive checks that a message sent with a file arrives with it.
func TestSendAndReceive(t *testing.T) {
	a, b := socketPair(t)

	file, err := os.CreateTemp(t.TempDir(), "file")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()

	if err := Send(a, map[string]string{"hello": "world"}, file); err != nil {
		t.Fatal(err)
	}

	var message map[string]string

	files, err := Receive(b, &message)
	if err != nil {
		t.Fatal(err)
	}
	defer CloseFiles(files)

	if message["hello"] != "world" || len(files) != 1 {
		t.Errorf("got %v with %d files, want hello: world with 1", message, len(files))
	}
}

// TestSendRefusesAMessageOverTheLimit checks that Send refuses a message over maxMessage bytes.
func TestSendRefusesAMessageOverTheLimit(t *testing.T) {
	a, _ := socketPair(t)

	err := Send(a, strings.Repeat("x", maxMessage))
	if err == nil || !strings.Contains(err.Error(), "over the") {
		t.Errorf("sending %d bytes: %v, want an error about the limit", maxMessage, err)
	}
}

// TestReceiveAfterClose checks that Receive returns ErrClosed once the other side has shut down.
func TestReceiveAfterClose(t *testing.T) {
	a, b := socketPair(t)
	if err := unix.Shutdown(a, unix.SHUT_WR); err != nil {
		t.Fatal(err)
	}

	var message map[string]string
	if _, err := Receive(b, &message); !errors.Is(err, ErrClosed) {
		t.Errorf("receiving after the other side closed: %v, want ErrClosed", err)
	}
}

// TestReceiveLargeMessage checks that a message of 100 KiB arrives whole, on a file
// descriptor and on a connection.
func TestReceiveLargeMessage(t *testing.T) {
	tests := []struct {
		name    string
		receive func(t *testing.T, fd int, message any) error
	}{
		{
			name: "fd",
			receive: func(_ *testing.T, fd int, message any) error {
				_, err := Receive(fd, message)
				return err
			},
		},
		{
			name: "conn",
			receive: func(t *testing.T, fd int, message any) error {
				t.Helper()

				conn, err := net.FileConn(os.NewFile(uintptr(fd), "conn"))
				if err != nil {
					t.Fatal(err)
				}
				defer conn.Close()

				_, err = ReceiveUnix(conn.(*net.UnixConn), message)

				return err
			},
		},
	}

	want := strings.Repeat("x", 100<<10)

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			a, b := socketPair(t)

			if err := Send(a, want); err != nil {
				t.Fatal(err)
			}

			var got string
			if err := test.receive(t, b, &got); err != nil || got != want {
				t.Errorf("received %d bytes, %v; want %d bytes", len(got), err, len(want))
			}
		})
	}
}
