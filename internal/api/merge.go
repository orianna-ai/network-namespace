package api

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
)

// Key says which route `r` is: its kind and its key fields, as String writes them. A kind's key
// fields say which route it is, and its other fields are settings that adding the route again
// updates.
func (r Route) Key() string {
	if r.Kind() == "" {
		return r.String()
	}

	words := []string{commandKind(r.Kind())}

	for _, f := range r.fields() {
		if f.key {
			for _, value := range f.get() {
				words = append(words, "--"+f.name, value)
			}
		}
	}

	return strings.Join(words, " ")
}

// merged is `r`, updated with the settings of `other`, a route of the same key: a single value
// `other` gives replaces `r`'s, and lists join.
func (r Route) merged(other Route) Route {
	switch {
	case r.ToInternet != nil:
		to := *r.ToInternet
		to.BlockedCIDRs = union(to.BlockedCIDRs, other.ToInternet.BlockedCIDRs)
		to.BlockedDomains = union(to.BlockedDomains, other.ToInternet.BlockedDomains)
		r.ToInternet = &to
	case r.ToHost != nil:
		to := *r.ToHost
		to.ExternalPort = cmp.Or(other.ToHost.ExternalPort, to.ExternalPort)
		r.ToHost = &to
	case r.ToDocker != nil:
		to, given := *r.ToDocker, other.ToDocker
		to.InternalPort = cmp.Or(given.InternalPort, to.InternalPort)
		to.DockerHost = cmp.Or(given.DockerHost, to.DockerHost)
		to.ExternalIP = cmp.Or(given.ExternalIP, to.ExternalIP)
		r.ToDocker = &to
	}

	return r
}

// union is the values in `a` or `b`, sorted, each once.
func union(a, b []string) []string {
	if len(a)+len(b) == 0 {
		return nil
	}

	values := slices.Concat(a, b)
	slices.Sort(values)

	return slices.Compact(values)
}

// MatchesKey reports whether `r` is of `filter`'s kind and has each key field `filter` sets.
func (r Route) MatchesKey(filter Route) bool {
	if r.Kind() != filter.Kind() {
		return false
	}

	values := r.values()

	for _, f := range filter.fields() {
		for _, value := range f.get() {
			if f.key && !slices.Contains(values[f.name], value) {
				return false
			}
		}
	}

	return true
}

// CheckSettings reports a single-value setting `filter` gives that `r` doesn't have, and the value
// `r` has instead.
func (r Route) CheckSettings(filter Route) error {
	values := r.values()

	for _, f := range filter.fields() {
		for _, value := range f.get() {
			if !f.key && !f.list && !slices.Contains(values[f.name], value) {
				return fmt.Errorf("%s has --%s %s, not %s",
					r.Key(), f.name, cmp.Or(strings.Join(values[f.name], ","), "unset"), value)
			}
		}
	}

	return nil
}

// HasListValues reports whether `r` gives values of a list field.
func (r Route) HasListValues() bool {
	return slices.ContainsFunc(r.fields(), func(f field) bool { return f.list && len(f.get()) > 0 })
}

// WithoutValues is `r` without the values of its list fields that `filter` gives.
func (r Route) WithoutValues(filter Route) Route {
	if r.ToInternet != nil && filter.ToInternet != nil {
		to, given := *r.ToInternet, filter.ToInternet
		to.BlockedCIDRs = without(to.BlockedCIDRs, given.BlockedCIDRs)
		to.BlockedDomains = without(to.BlockedDomains, given.BlockedDomains)
		r.ToInternet = &to
	}

	return r
}

// without is `values` without those in `removed`.
func without(values, removed []string) []string {
	return slices.DeleteFunc(slices.Clone(values), func(v string) bool {
		return slices.Contains(removed, v)
	})
}

// values are the values of `r`'s fields, by name.
func (r Route) values() map[string][]string {
	values := map[string][]string{}
	for _, f := range r.fields() {
		values[f.name] = f.get()
	}

	return values
}
