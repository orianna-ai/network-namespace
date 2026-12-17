//go:build linux

package e2e

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/orianna-ai/network-namespace/internal/api"
)

// TestSignalledDaemonEndsBeforeItsSocketGoes checks that a daemon ended by a signal has removed
// the namespace's Docker objects by the time its API socket is gone. create starts a namespace of
// the same name once the socket is gone, whose objects carry the same label, so a daemon still
// removing them then would remove the new namespace's.
func TestSignalledDaemonEndsBeforeItsSocketGoes(t *testing.T) {
	c := newCLI(t)

	tests := []struct {
		name   string
		signal syscall.Signal
	}{
		{name: "SIGTERM", signal: syscall.SIGTERM},
		{name: "SIGINT", signal: syscall.SIGINT},
		{name: "SIGHUP", signal: syscall.SIGHUP},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			docker := startSlowDocker(t)

			c := c.with(t)
			c.env = append(slices.Clone(c.env), "DOCKER_HOST="+docker.host)
			c.namespace("signalled", "to-docker")

			if err := syscall.Kill(daemonPID(t, c, "signalled"), test.signal); err != nil {
				t.Fatal(err)
			}

			socket := c.dir().Namespace("signalled").APISocket()
			gone := func() bool { _, err := os.Lstat(socket); return err != nil }

			if !eventually(gone, 30*time.Second) {
				t.Fatal("the API socket outlived the daemon")
			}

			want := []string{"/containers/c1", "/volumes/v1", "/networks/n1"}
			if got := docker.removed(); !slices.Equal(got, want) {
				t.Errorf("removed %q by the time the API socket was gone, want %q", got, want)
			}
		})
	}
}

// daemonPID is the pid of the daemon of the namespace `name`: the parent of its helper.
func daemonPID(t *testing.T, c cli, name string) int {
	t.Helper()

	var namespace api.Namespace
	if out, _ := c.run("get", name); json.Unmarshal([]byte(out), &namespace) != nil {
		t.Fatalf("get %s: %q", name, out)
	}

	stat, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", namespace.Status.PID))
	if err != nil {
		t.Fatal(err)
	}

	fields := strings.Fields(string(stat[strings.LastIndexByte(string(stat), ')')+1:]))

	var daemon int
	if _, err := fmt.Sscan(fields[1], &daemon); err != nil {
		t.Fatal(err)
	}

	return daemon
}

// slowDocker is a fake Docker daemon with one container, volume and network, which takes a while
// to remove each and records what it removed.
type slowDocker struct {
	// host is the daemon's address, as DOCKER_HOST names it.
	host string

	// mu guards deleted.
	mu sync.Mutex

	// deleted are the paths of the objects removed.
	deleted []string
}

// startSlowDocker serves a slowDocker until the test ends.
func startSlowDocker(t *testing.T) *slowDocker {
	t.Helper()

	docker := &slowDocker{}
	server := httptest.NewServer(docker)
	t.Cleanup(server.Close)

	docker.host = "tcp://" + server.Listener.Addr().String()

	return docker
}

func (f *slowDocker) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch {
	case r.Method == http.MethodDelete:
		time.Sleep(500 * time.Millisecond)

		f.mu.Lock()
		f.deleted = append(f.deleted, r.URL.Path)
		f.mu.Unlock()
	case r.URL.Path == "/containers/json":
		_, _ = io.WriteString(w, `[{"Id":"c1"}]`)
	case r.URL.Path == "/volumes":
		_, _ = io.WriteString(w, `{"Volumes":[{"Name":"v1"}]}`)
	case r.URL.Path == "/networks":
		_, _ = io.WriteString(w, `[{"Id":"n1"}]`)
	default:
		http.NotFound(w, r)
	}
}

// removed is the paths of the objects removed so far.
func (f *slowDocker) removed() []string {
	f.mu.Lock()
	defer f.mu.Unlock()

	return slices.Clone(f.deleted)
}
