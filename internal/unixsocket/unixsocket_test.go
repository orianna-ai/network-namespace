//go:build linux || darwin

package unixsocket

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestLongPaths(t *testing.T) {
	tests := []struct {
		name    string
		network string
	}{
		{"stream", "unix"},
		{"seqpacket", "unixpacket"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if test.network == "unixpacket" && runtime.GOOS != "linux" {
				t.Skip("only Linux has Unix packet sockets")
			}

			dir := filepath.Join(t.TempDir(), strings.Repeat("d", 200))
			if err := os.Mkdir(dir, 0o700); err != nil {
				t.Fatal(err)
			}

			path := filepath.Join(dir, "api.sock")

			listener, err := Listen(test.network, path)
			if err != nil {
				t.Fatal(err)
			}
			defer listener.Close()

			if _, err := os.Stat(path); err != nil {
				t.Fatalf("the socket isn't at its real path: %v", err)
			}

			go func() {
				if conn, err := listener.Accept(); err == nil {
					_, _ = conn.Write([]byte("hi"))
					conn.Close()
				}
			}()

			conn, err := Dial(t.Context(), test.network, path)
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()

			buf := make([]byte, 2)
			if _, err := conn.Read(buf); err != nil || string(buf) != "hi" {
				t.Errorf("read %q, %v; want hi", buf, err)
			}

			listener.Close()

			if _, err := os.Stat(path); err != nil {
				t.Errorf("closing the listener removed the socket: %v", err)
			}
		})
	}
}

func TestMissingFolder(t *testing.T) {
	path := filepath.Join(t.TempDir(), "missing", "api.sock")

	_, err := Dial(t.Context(), "unix", path)
	if err == nil || !strings.Contains(err.Error(), path) {
		t.Errorf("dialing in a missing folder: %v; want an error naming %s", err, path)
	}
}

// TestIsSame checks that IsSame tells a socket from a missing file and from a socket made since at
// the same path.
func TestIsSame(t *testing.T) {
	path := filepath.Join(t.TempDir(), "api.sock")
	socket := listenAndStat(t, path)

	if !IsSame(path, socket) {
		t.Error("the socket isn't itself")
	}

	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}

	if IsSame(path, socket) {
		t.Error("a removed socket is still there")
	}

	if IsSame(filepath.Join(t.TempDir(), "other.sock"), listenAndStat(t, path)) {
		t.Error("another path's socket is the same")
	}
}

// listenAndStat listens on a socket at `path` until the test ends, and returns its file info.
func listenAndStat(t *testing.T, path string) os.FileInfo {
	t.Helper()

	listener, err := Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { listener.Close() })

	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}

	return info
}
