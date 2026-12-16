//go:build linux

package dockerproxy

import (
	"net/http"
	"net/http/httptest"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"testing"
)

// TestRemove checks that Remove removes the namespace's containers with their anonymous volumes,
// then its volumes, then its networks, asking the daemon only for the namespace's own.
func TestRemove(t *testing.T) {
	tests := []struct {
		name string
		list map[string]string
		want []string
	}{
		{
			name: "everything",
			list: map[string]string{
				"/containers/json": `[{"Id":"c1"},{"Id":"c2"}]`,
				"/volumes":         `{"Volumes":[{"Name":"app_pgdata"}],"Warnings":null}`,
				"/networks":        `[{"Id":"n1"}]`,
			},
			want: []string{
				"/containers/c1 force=1&v=1",
				"/containers/c2 force=1&v=1",
				"/volumes/app_pgdata ",
				"/networks/n1 ",
			},
		},
		{
			name: "nothing",
			list: map[string]string{
				"/containers/json": `[]`,
				"/volumes":         `{"Volumes":null}`,
				"/networks":        `[]`,
			},
			want: nil,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			var (
				mu      sync.Mutex
				removed []string
			)

			docker := func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodDelete {
					mu.Lock()

					removed = append(removed, r.URL.Path+" "+r.URL.RawQuery)
					mu.Unlock()

					w.WriteHeader(http.StatusNoContent)

					return
				}

				if !strings.Contains(r.URL.Query().Get("filters"), Label+"=a") {
					http.Error(w, "unfiltered list", http.StatusBadRequest)
					return
				}

				_, _ = w.Write([]byte(test.list[r.URL.Path]))
			}

			server := httptest.NewServer(http.HandlerFunc(docker))
			t.Cleanup(server.Close)

			proxy, err := New("a", netip.Addr{}, "tcp://"+server.Listener.Addr().String(), nil)
			if err != nil {
				t.Fatal(err)
			}

			proxy.Remove()

			if !slices.Equal(removed, test.want) {
				t.Errorf("removed %q, want %q", removed, test.want)
			}
		})
	}
}
