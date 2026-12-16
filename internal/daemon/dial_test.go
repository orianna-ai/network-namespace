//go:build linux

package daemon

import (
	"errors"
	"maps"
	"net/netip"
	"slices"
	"testing"
	"time"
)

// TestLogRefusedForgets checks that logRefused remembers each destination it logged, and forgets
// those last refused over a minute ago.
func TestLogRefusedForgets(t *testing.T) {
	old := netip.MustParseAddrPort("10.0.0.1:80")
	recent := netip.MustParseAddrPort("10.0.0.2:80")
	next := netip.MustParseAddrPort("10.0.0.3:80")

	d := &Daemon{refused: map[netip.AddrPort]time.Time{
		old:    time.Now().Add(-2 * time.Minute),
		recent: time.Now(),
	}}

	d.logRefused(next, errors.New("refused"))

	got := slices.SortedFunc(maps.Keys(d.refused), netip.AddrPort.Compare)
	if want := []netip.AddrPort{recent, next}; !slices.Equal(got, want) {
		t.Errorf("remembers %v, want %v", got, want)
	}
}
