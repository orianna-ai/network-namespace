//go:build linux

package seqpacket

import (
	"errors"
	"os"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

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
	defer Close(files)

	if message["hello"] != "world" || len(files) != 1 {
		t.Errorf("got %v with %d files, want hello: world with 1", message, len(files))
	}
}

func TestSendRefusesAMessageOverTheLimit(t *testing.T) {
	a, _ := socketPair(t)

	err := Send(a, strings.Repeat("x", maxMessage))
	if err == nil || !strings.Contains(err.Error(), "over the") {
		t.Errorf("sending %d bytes: %v, want an error about the limit", maxMessage, err)
	}
}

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
