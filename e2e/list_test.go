//go:build linux

package e2e

import (
	"encoding/json"
	"io"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/orianna-ai/network-namespace/internal/api"
	"github.com/orianna-ai/network-namespace/internal/paths"
	"github.com/orianna-ai/network-namespace/internal/unixsocket"
)

// TestListAndDelete checks that list shows a running namespace, and delete ends the commands in it
// and the namespace.
func TestListAndDelete(t *testing.T) {
	c := newCLI(t)
	c.namespace("web")

	command := c.start("exec", "web", "--", "sleep", "60")

	exited := make(chan struct{})

	go func() {
		_ = command.Wait()

		close(exited)
	}()

	var listed []api.Namespace
	if out, _ := c.run("list"); json.Unmarshal([]byte(out), &listed) != nil ||
		len(listed) != 1 || listed[0].Name != "web" || listed[0].Status == nil {
		t.Errorf("list = %q, want web with its status", out)
	}

	if _, code := c.run("delete", "web"); code != 0 {
		t.Fatalf("delete exited %d", code)
	}

	select {
	case <-exited:
	case <-time.After(5 * time.Second):
		t.Error("the command exec started outlived delete")
	}

	if _, code := c.run("get", "web"); code == 0 {
		t.Error("get found web after delete")
	}
}

// TestListBrokenNamespace checks that list shows a namespace that doesn't answer with an error,
// says why on stderr, and lists the others.
func TestListBrokenNamespace(t *testing.T) {
	c := newCLI(t)
	c.namespace("fine")

	if err := os.MkdirAll(paths.NamespaceDir(c.dir(), "broken"), 0o700); err != nil {
		t.Fatal(err)
	}

	l, err := unixsocket.Listen("unix", paths.APISocket(c.dir(), "broken"))
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()

	go func() {
		for {
			conn, err := l.Accept()
			if err != nil {
				return
			}

			_, _ = io.Copy(io.Discard, io.LimitReader(conn, 1))
			conn.Close()
		}
	}()

	var listed []struct {
		Name  string `json:"name"`
		Error string `json:"error"`
	}

	out, stderr, code := c.runWithStderr("list")
	if code != 0 || json.Unmarshal([]byte(out), &listed) != nil || len(listed) != 2 ||
		listed[0].Name != "broken" || listed[0].Error == "" ||
		listed[1].Name != "fine" || listed[1].Error != "" ||
		!strings.Contains(stderr, "broken:") {
		t.Errorf("list exited %d: %q, %q; want broken with an error, then fine", code, out, stderr)
	}
}

// TestListNothingRunning checks that list prints [] when no namespace is running.
func TestListNothingRunning(t *testing.T) {
	c := newCLI(t)

	if out, code := c.run("list"); code != 0 || out != "[]\n" {
		t.Errorf("list with nothing running exited %d: %q, want []", code, out)
	}
}
