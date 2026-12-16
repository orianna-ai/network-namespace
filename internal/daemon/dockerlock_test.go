package daemon

import (
	"net/netip"
	"strings"
	"testing"
)

func TestLockDockerIP(t *testing.T) {
	dir := t.TempDir()
	ip := netip.MustParseAddr("127.0.0.2")

	lock, err := lockDockerIP(dir, ip, "a")
	if err != nil {
		t.Fatal(err)
	}

	if _, err := lockDockerIP(dir, ip, "b"); err == nil || !strings.Contains(err.Error(), `"a"`) {
		t.Errorf("got %v, want an error naming a", err)
	}

	other, err := lockDockerIP(dir, netip.MustParseAddr("127.0.0.3"), "b")
	if err != nil {
		t.Fatalf("another address: %v", err)
	}

	other.unlock()
	lock.unlock()

	lock, err = lockDockerIP(dir, ip, "b")
	if err != nil {
		t.Fatalf("after unlock: %v", err)
	}

	lock.unlock()
}
