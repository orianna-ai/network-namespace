package shim

import (
	"fmt"
	"io"
	"maps"
	"os"
	"slices"
	"strings"

	"github.com/orianna-ai/network-namespace/internal/api"
)

// WriteRoutes writes `routes`' to the host and to the internet to the file at `path`, for the
// library to read, in the order of their names. It replaces the file whole, so the library never
// reads half of it.
func WriteRoutes(path string, routes map[string]api.Route) error {
	var b strings.Builder
	if err := formatRoutes(&b, routes); err != nil {
		return err
	}

	temp := path + ".new"
	if err := os.WriteFile(temp, []byte(b.String()), 0o600); err != nil {
		return err
	}

	return os.Rename(temp, path)
}

// formatRoutes writes `routes` as the library reads them: a line for each route to the host or to
// the internet, and one for each range a route to the internet blocks, after it.
func formatRoutes(w io.Writer, routes map[string]api.Route) error {
	for _, name := range slices.Sorted(maps.Keys(routes)) {
		route := routes[name]

		switch {
		case route.ToHost != nil:
			fmt.Fprintf(w, "host %d %d\n", route.ToHost.InternalPort, route.ToHost.ExternalPort)
		case route.ToInternet != nil:
			if err := formatInternet(w, *route.ToInternet); err != nil {
				return err
			}
		}
	}

	return nil
}

// formatInternet writes `route` and the ranges it blocks.
func formatInternet(w io.Writer, route api.ToInternet) error {
	fmt.Fprintf(w, "internet %d\n", route.ExternalPort)

	for _, cidr := range route.BlockedCIDRs {
		prefix, err := api.ParseCIDR(cidr)
		if err != nil {
			return err
		}

		fmt.Fprintf(w, "blocked %s\n", prefix)
	}

	return nil
}
