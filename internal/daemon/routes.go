//go:build linux || darwin

package daemon

import (
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"strings"

	"github.com/orianna-ai/network-namespace/internal/api"
)

// replace changes the namespace's routes to `spec`'s. `spec`'s other fields must be empty or what
// they are. If the change fails partway, the namespace goes back to its spec as it was.
func (d *Daemon) replace(spec api.NamespaceSpec) error {
	d.mu.Lock()
	defer d.mu.Unlock()

	spec, err := d.checkUpdate(spec)
	if err != nil {
		return err
	}

	return d.change(spec.WithDefaultBlocks())
}

// AddRoutes adds `spec`'s routes to the namespace's as [api.NamespaceSpec.AddRoute] does, each in
// place of the route of its name. `spec`'s other fields must be empty or what they are. If the
// change fails partway, the namespace goes back to its spec as it was.
func (d *Daemon) AddRoutes(spec api.NamespaceSpec) error {
	d.mu.Lock()
	defer d.mu.Unlock()

	spec, err := d.checkUpdate(spec)
	if err != nil {
		return err
	}

	updated := d.spec
	updated.Routes = maps.Clone(d.spec.Routes)

	for _, name := range spec.RouteNames() {
		if err := d.addRoute(&updated, name, spec.Routes[name]); err != nil {
			return err
		}
	}

	return d.change(updated)
}

// checkUpdate checks `spec` as a change to the namespace, with mu held, and returns it with the
// namespace's subnet and MTU and the defaults filled in. It refuses it once Close has begun, if
// it's invalid, and if it changes the subnet or MTU.
func (d *Daemon) checkUpdate(spec api.NamespaceSpec) (api.NamespaceSpec, error) {
	if d.closed {
		return api.NamespaceSpec{}, ErrClosed
	}

	if err := spec.Validate(); err != nil {
		return api.NamespaceSpec{}, err
	}

	if err := d.checkImmutable(spec); err != nil {
		return api.NamespaceSpec{}, err
	}

	spec.Subnet, spec.MTU = d.spec.Subnet, d.spec.MTU

	return spec.WithDefaults(), nil
}

// ErrClosed is returned when the routes are changed once the namespace has begun to end.
var ErrClosed = errors.New("the namespace is ending")

// ErrNoRoute is returned when RemoveRoutes is given a name no route has.
var ErrNoRoute = errors.New("no route is named")

// RemoveRoutes removes the routes named `names`. It's an error, which changes nothing, if the
// namespace has no route of one of the names.
func (d *Daemon) RemoveRoutes(names []string) error {
	d.mu.Lock()
	defer d.mu.Unlock()

	if d.closed {
		return ErrClosed
	}

	spec := d.spec
	spec.Routes = maps.Clone(d.spec.Routes)

	for _, name := range names {
		if _, ok := spec.Routes[name]; !ok {
			return fmt.Errorf("%w %s", ErrNoRoute, name)
		}

		delete(spec.Routes, name)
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

	before := d.spec.ToDocker()
	d.spec = spec

	d.removeDocker(before, spec.ToDocker())

	return nil
}

// addRoute adds `route` as `name` to `spec`, a copy of the namespace's spec, as
// [api.NamespaceSpec.AddRoute] does. It also refuses a host port a route of another name listens
// on that the spec left to be picked.
func (d *Daemon) addRoute(spec *api.NamespaceSpec, name string, route api.Route) error {
	if err := api.CheckClash(d.routes, name, route); err != nil {
		return err
	}

	return spec.AddRoute(name, route)
}

// checkImmutable reports a change to a field that can't change while the namespace runs.
func (d *Daemon) checkImmutable(spec api.NamespaceSpec) error {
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
