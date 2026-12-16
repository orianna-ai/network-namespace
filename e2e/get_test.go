//go:build linux

package e2e

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/orianna-ai/network-namespace/internal/api"
	"github.com/orianna-ai/network-namespace/internal/paths"
)

// TestStatusDir checks that status.dir is the namespace's folder, which holds its log.
func TestStatusDir(t *testing.T) {
	c := newCLI(t)

	var namespace api.Namespace
	if err := json.Unmarshal([]byte(c.namespace("dir")), &namespace); err != nil {
		t.Fatal(err)
	}

	if want := paths.NamespaceDir(c.dir(), "dir"); namespace.Status.Dir != want {
		t.Errorf("status.dir = %q, want %q", namespace.Status.Dir, want)
	}

	if _, err := os.Stat(filepath.Join(namespace.Status.Dir, "log")); err != nil {
		t.Errorf("no log in status.dir: %v", err)
	}
}
