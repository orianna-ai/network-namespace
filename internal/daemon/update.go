package daemon

import (
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"slices"
	"strings"

	"github.com/orianna-ai/network-namespace/internal/api"
)

// Update changes the namespace's routes to `spec`'s, or, if `add`, adds `spec`'s routes to its own
// as [api.NamespaceSpec.AddRoute] does. `spec`'s other fields must be empty or what they are. If
// the change fails partway, the namespace goes back to its spec as it was.
func (d *Daemon) Update(spec api.NamespaceSpec, add bool) error {
	d.mu.Lock()
	defer d.mu.Unlock()

	if d.closed {
		return ErrClosed
	}

	if err := d.fixed(spec); err != nil {
		return err
	}

	spec.Subnet, spec.MTU = d.spec.Subnet, d.spec.MTU
	spec = spec.WithDefaults()

	if err := spec.Validate(); err != nil {
		return err
	}

	if add {
		routes := spec.Routes

		spec.Routes = slices.Clone(d.spec.Routes)
		for _, route := range routes {
			d.addRoute(&spec, route)
		}
	}

	return d.change(spec)
}

// ErrClosed is returned when the routes are changed once the namespace has begun to end.
var ErrClosed = errors.New("the namespace is ending")

// ErrNoRoute is returned when no route matches the one RemoveRoutes is given.
var ErrNoRoute = errors.New("no route matches")

// RemoveRoutes removes the routes that match `filter`, as [api.Route.Matches] has it. An inbound
// route whose host port was picked matches the port it picked, too.
func (d *Daemon) RemoveRoutes(filter api.Route) error {
	d.mu.Lock()
	defer d.mu.Unlock()

	if d.closed {
		return ErrClosed
	}

	spec := d.spec
	spec.Routes = []api.Route{}

	for i, route := range d.spec.Routes {
		if !route.Matches(filter) && (i >= len(d.routes) || !d.routes[i].Matches(filter)) {
			spec.Routes = append(spec.Routes, route)
		}
	}

	if len(spec.Routes) == len(d.spec.Routes) {
		return fmt.Errorf("%w %s", ErrNoRoute, filter)
	}

	return d.change(spec)
}

// change makes `spec` the namespace's spec. If that fails partway, the namespace goes back to
// its spec as it was. The caller holds d.mu.
func (d *Daemon) change(spec api.NamespaceSpec) error {
	if err := d.apply(spec); err != nil {
		if restoreErr := d.apply(d.spec); restoreErr != nil {
			slog.Error("restore the spec after a failed update", "err", restoreErr)
		}

		return err
	}

	d.spec = spec

	return nil
}

// addRoute adds `route` to `spec`, a copy of the namespace's spec, as [api.NamespaceSpec.AddRoute]
// does, except that it replaces an inbound route on the host port that route listens on, even if
// the spec left the port to be picked.
func (d *Daemon) addRoute(spec *api.NamespaceSpec, route api.Route) {
	clashes := func(running api.Route) bool { return api.Clash(running, route) }

	if i := slices.IndexFunc(d.routes, clashes); i >= 0 &&
		!reflect.DeepEqual(spec.Routes[i], route) {
		spec.Routes[i] = route
		return
	}

	spec.AddRoute(route)
}

// fixed reports a change to a field update can't change.
func (d *Daemon) fixed(spec api.NamespaceSpec) error {
	var changed []string

	if spec.Subnet != "" && spec.Subnet != d.spec.Subnet {
		changed = append(changed, "subnet")
	}

	if spec.MTU != 0 && spec.MTU != d.spec.MTU {
		changed = append(changed, "mtu")
	}

	if len(changed) > 0 {
		return fmt.Errorf(
			"can't change %s of a running namespace: delete it first",
			strings.Join(changed, ", "),
		)
	}

	return nil
}
