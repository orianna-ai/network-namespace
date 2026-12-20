//go:build linux

package dockerproxy

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// The paths of the Docker API calls whose names names translates, with or without a version.
var (
	// objectPath names a container, network or volume: its kind, its name or ID, and the rest.
	objectPath = regexp.MustCompile(`^(/v[0-9.]+)?/(containers|networks|volumes)/([^/]+)(/.*)?$`)

	// listPath lists containers, networks, volumes or Docker's events, or prunes containers,
	// networks or volumes.
	listPath = regexp.MustCompile(
		`^(/v[0-9.]+)?/(containers/json|networks|volumes|events|` +
			`(containers|networks|volumes)/prune)$`,
	)

	// connectPath connects a container to a network, or disconnects it.
	connectPath = regexp.MustCompile(`^(/v[0-9.]+)?/networks/[^/]+/(connect|disconnect)$`)

	// eventsPath streams Docker's events.
	eventsPath = regexp.MustCompile(`^(/v[0-9.]+)?/events$`)

	// renamePath renames a container.
	renamePath = regexp.MustCompile(`^(/v[0-9.]+)?/containers/[^/]+/rename$`)

	// versionPrefix is the API version a path may start with.
	versionPrefix = regexp.MustCompile(`^/v[0-9.]+`)
)

// verbs are the words after /containers/, /networks/ or /volumes/ that name an action, not an
// object.
var verbs = []string{"create", "json", "prune"}

// eventTypes are the types of Docker's events whose actors are containers, networks or volumes.
var eventTypes = []string{"container", "network", "volume"}

// builtinNetworks are the network modes every Docker daemon has, which belong to no namespace and
// take no aliases.
var builtinNetworks = []string{"", "bridge", "default", "host", "none"}

// object is a JSON object whose members are decoded as they're needed.
type object = map[string]json.RawMessage

// names gives a namespace its own container, network and volume names on a shared Docker daemon.
// The daemon stores a name a command gives with a dot and the namespace's name after it, so two
// namespaces can both use it, and names translates it both ways. A name the namespace has no object
// of passes through as it is, so a command can still use the host's. Lists, prunes and events
// see only the namespace's own objects.
type names struct {
	// namespace is the namespace's name.
	namespace string

	// get calls the Docker daemon's GET `path`, and decodes its JSON answer into `v` unless `v` is
	// nil.
	get func(path string, v any) error
}

// scope is the daemon's name for the namespace's `name`.
func (n *names) scope(name string) string {
	if name == "" {
		return ""
	}

	return name + "." + n.namespace
}

// unscope is the name a command gave for the daemon's `name`.
func (n *names) unscope(name string) string {
	return strings.TrimSuffix(name, "."+n.namespace)
}

// inspectPath is the path that inspects the object of `kind` (containers, networks or volumes)
// called `name`.
func inspectPath(kind, name string) string {
	inspect := "/" + kind + "/" + url.PathEscape(name)
	if kind == "containers" {
		inspect += "/json"
	}

	return inspect
}

// exists reports whether the daemon has an object of `kind` called `name`.
func (n *names) exists(kind, name string) bool {
	return n.get(inspectPath(kind, name), nil) == nil
}

// owner is the name of the namespace that created the object of `kind` that `ref` names, or ""
// if none did or the daemon has no such object.
func (n *names) owner(kind, ref string) string {
	var inspect struct {
		Labels map[string]string
		Config struct{ Labels map[string]string }
	}

	if n.get(inspectPath(kind, ref), &inspect) != nil {
		return ""
	}

	return cmp.Or(inspect.Labels[Label], inspect.Config.Labels[Label])
}

// resolve is the daemon's name for `ref`, the name or ID of an object of `kind` that a command
// gives: the namespace's own object of that name if there is one, else `ref` as it is. An ID or
// a builtin network has no object of that name, so it passes as it is. An object another
// namespace created is the namespace's own name for `ref` instead, which names nothing, so the
// command finds no such object, as if the other namespace's weren't there.
func (n *names) resolve(kind, ref string) string {
	scoped := n.scope(ref)
	if n.exists(kind, scoped) {
		return scoped
	}

	if owner := n.owner(kind, ref); owner != "" && owner != n.namespace {
		return scoped
	}

	return ref
}

// resolveVolume is the daemon's name for the volume `name` that a container mounts, which the
// daemon creates if it doesn't exist: the namespace's own, unless only the host has one so named.
func (n *names) resolveVolume(name string) string {
	if n.resolve("volumes", name) == name && n.exists("volumes", name) {
		return name
	}

	return n.scope(name)
}

// scopeRequest translates the names in `r` for the daemon, and limits a list, prune or events
// request to the namespace's own objects.
func (n *names) scopeRequest(r *http.Request) error {
	// Cleans the path to match Docker API routes, not to read files.
	// nosemgrep: go.lang.security.filepath-clean-misuse.filepath-clean-misuse
	clean := path.Clean(r.URL.Path)
	query := r.URL.Query()
	given := query.Get("name")

	if listPath.MatchString(clean) {
		if err := n.scopeFilters(query); err != nil {
			return err
		}

		r.URL.RawQuery = query.Encode()
	}

	if given != "" && (containerCreatePath.MatchString(clean) || renamePath.MatchString(clean)) {
		query.Set("name", n.scope(given))
		r.URL.RawQuery = query.Encode()
	}

	r.URL.Path, r.URL.RawPath = n.scopePath(clean), ""

	if r.Method != http.MethodPost {
		return nil
	}

	return n.scopeBody(r, given)
}

// scopePath translates the name of the object `clean` names, if it names one.
func (n *names) scopePath(clean string) string {
	match := objectPath.FindStringSubmatch(clean)
	if match == nil || slices.Contains(verbs, match[3]) {
		return clean
	}

	return match[1] + "/" + match[2] + "/" + n.resolve(match[2], match[3]) + match[4]
}

// scopeBody translates the names in the body of a request that creates a container, network or
// volume, or connects a container to a network. `given` is the name the request gives a new
// container.
func (n *names) scopeBody(r *http.Request, given string) error {
	var edit func(object) error

	switch {
	case containerCreatePath.MatchString(r.URL.Path):
		edit = func(create object) error { return n.scopeCreate(create, given) }
	case volumeOrNetworkCreatePath.MatchString(r.URL.Path):
		edit = func(create object) error { return editString(create, "Name", n.scope) }
	case connectPath.MatchString(r.URL.Path):
		match := objectPath.FindStringSubmatch(r.URL.Path)
		edit = func(connect object) error {
			if err := n.scopeConnect(connect); err != nil || match[4] != "/connect" {
				return err
			}

			return n.aliasConnect(connect, match[3])
		}
	default:
		return nil
	}

	return rewriteRequest(r, func(body []byte) ([]byte, error) {
		create, err := decodeObject(body)
		if err != nil {
			return nil, err
		}

		if err := edit(create); err != nil {
			return nil, err
		}

		return json.Marshal(create)
	})
}

// scopeCreate translates the names in a container create request's body, and adds `given`, the
// name the request gives the container, as an alias on its networks, so DNS still resolves it.
func (n *names) scopeCreate(create object, given string) error {
	host := object{}
	if err := decodeMember(create, "HostConfig", &host); err != nil {
		return err
	}

	err := errors.Join(
		editMember(host, "Binds", n.scopeEach(n.scopeBind)),
		editMember(host, "VolumesFrom", n.scopeEach(n.scopeVolumesFrom)),
		editMember(host, "Links", n.scopeEach(n.scopeLink)),
		editMember(host, "Mounts", n.scopeMounts),
		editString(host, "NetworkMode", n.scopeNetworkMode),
	)
	if err != nil {
		return err
	}

	if member(create, "HostConfig") != nil {
		if err := setMember(create, "HostConfig", host); err != nil {
			return err
		}
	}

	var mode string

	_ = decodeMember(host, "NetworkMode", &mode)

	return n.scopeEndpoints(create, mode, given)
}

// scopeEach translates each string in a list with `scope`.
func (n *names) scopeEach(scope func(string) string) func(*[]string) error {
	return func(list *[]string) error {
		for i, s := range *list {
			(*list)[i] = scope(s)
		}

		return nil
	}
}

// scopeBind translates the volume of a bind, SOURCE:TARGET[:OPTIONS], if its source is a volume's
// name, not a path.
func (n *names) scopeBind(bind string) string {
	source, rest, found := strings.Cut(bind, ":")
	if !found || source == "" || strings.ContainsAny(source[:1], "/.~") {
		return bind
	}

	return n.resolveVolume(source) + ":" + rest
}

// scopeVolumesFrom translates the container of a volumes-from, CONTAINER[:MODE].
func (n *names) scopeVolumesFrom(from string) string {
	ref, mode, found := strings.Cut(from, ":")
	if ref = n.resolve("containers", ref); found {
		return ref + ":" + mode
	}

	return ref
}

// scopeLink translates the container of a link, CONTAINER:ALIAS.
func (n *names) scopeLink(link string) string {
	ref, alias, found := strings.Cut(link, ":")
	if ref = n.resolve("containers", strings.TrimPrefix(ref, "/")); found {
		return ref + ":" + alias
	}

	return ref
}

// scopeMounts translates the source of each mount of type volume.
func (n *names) scopeMounts(mounts *[]object) error {
	for _, mount := range *mounts {
		var kind string
		if decodeMember(mount, "Type", &kind) != nil || kind != "volume" {
			continue
		}

		if err := editString(mount, "Source", n.scopeMountSource); err != nil {
			return err
		}
	}

	return nil
}

// scopeMountSource translates a volume mount's source, which is empty for an anonymous volume.
func (n *names) scopeMountSource(source string) string {
	if source == "" {
		return ""
	}

	return n.resolveVolume(source)
}

// scopeNetworkMode translates a network mode: a network, or container:CONTAINER.
func (n *names) scopeNetworkMode(mode string) string {
	if ref, ok := strings.CutPrefix(mode, "container:"); ok {
		return "container:" + n.resolve("containers", ref)
	}

	return n.resolve("networks", mode)
}

// scopeEndpoints translates the networks a container create request's body connects the
// container to, and adds `given`, the container's name, as an alias on each, including `mode`,
// its network mode.
func (n *names) scopeEndpoints(create object, mode, given string) error {
	networking := object{}
	if err := decodeMember(create, "NetworkingConfig", &networking); err != nil {
		return err
	}

	endpoints := map[string]object{}
	if err := decodeMember(networking, "EndpointsConfig", &endpoints); err != nil {
		return err
	}

	scoped := make(map[string]object, len(endpoints)+1)
	for network, endpoint := range endpoints {
		scoped[n.resolve("networks", network)] = endpoint
	}

	if _, ok := scoped[mode]; !ok && given != "" && takesAliases(mode) {
		scoped[mode] = object{}
	}

	for network, endpoint := range scoped {
		if given == "" || !takesAliases(network) {
			continue
		}

		if endpoint == nil {
			endpoint = object{}
			scoped[network] = endpoint
		}

		if err := addAlias(endpoint, given); err != nil {
			return err
		}
	}

	if len(scoped) == 0 {
		return nil
	}

	return errors.Join(
		setMember(networking, "EndpointsConfig", scoped),
		setMember(create, "NetworkingConfig", networking),
	)
}

// scopeConnect translates the container a connect or disconnect request's body names.
func (n *names) scopeConnect(connect object) error {
	return editString(connect, "Container", func(ref string) string {
		return n.resolve("containers", ref)
	})
}

// aliasConnect adds the name the command gave the container a connect request's body names, as an
// alias on `network`, so DNS still resolves it there.
func (n *names) aliasConnect(connect object, network string) error {
	var ref string

	_ = decodeMember(connect, "Container", &ref)

	var inspect struct{ Name string }

	inspectPath := "/containers/" + url.PathEscape(ref) + "/json"
	if !takesAliases(network) || n.get(inspectPath, &inspect) != nil {
		return nil
	}

	name := strings.TrimPrefix(inspect.Name, "/")
	if n.unscope(name) == name {
		return nil
	}

	endpoint := object{}
	if err := decodeMember(connect, "EndpointConfig", &endpoint); err != nil {
		return err
	}

	if err := addAlias(endpoint, n.unscope(name)); err != nil {
		return err
	}

	return setMember(connect, "EndpointConfig", endpoint)
}

// takesAliases reports whether a container on the network mode `mode` can have aliases: whether
// it's a network the namespace or the host made, not a builtin one or another container's.
func takesAliases(mode string) bool {
	return !slices.Contains(builtinNetworks, mode) && !strings.HasPrefix(mode, "container:")
}

// addAlias adds `alias` to an endpoint's aliases, unless it's there.
func addAlias(endpoint object, alias string) error {
	aliases := make([]string, 0, 1)
	if err := decodeMember(endpoint, "Aliases", &aliases); err != nil {
		return err
	}

	if slices.Contains(aliases, alias) {
		return nil
	}

	return setMember(endpoint, "Aliases", append(aliases, alias))
}

// editMember edits the member `key` of `o` with `edit`, if it's there.
func editMember[T any](o object, key string, edit func(*T) error) error {
	if member(o, key) == nil {
		return nil
	}

	var value T
	if err := decodeMember(o, key, &value); err != nil {
		return err
	}

	if err := edit(&value); err != nil {
		return err
	}

	return setMember(o, key, value)
}

// editString replaces the string member `key` of `o` with what `edit` makes of it, if it's there.
func editString(o object, key string, edit func(string) string) error {
	return editMember(o, key, func(s *string) error {
		*s = edit(*s)
		return nil
	})
}

// scopeFilters adds the namespace's label to the filters of a list, prune or events request's
// query, and lets its name filters match the daemon's names: see scopeNamePattern.
func (n *names) scopeFilters(query url.Values) error {
	filters, err := decodeFilters(query.Get("filters"))
	if err != nil {
		return err
	}

	if filters["label"] == nil {
		filters["label"] = map[string]bool{}
	}

	filters["label"][Label+"="+n.namespace] = true

	if patterns := filters["name"]; patterns != nil {
		filters["name"] = make(map[string]bool, len(patterns))
		for pattern, on := range patterns {
			filters["name"][n.scopeNamePattern(pattern)] = on
		}
	}

	encoded, err := json.Marshal(filters)
	query.Set("filters", string(encoded))

	return err
}

// decodeFilters decodes a request's filters. Docker reads them as {"label": {"KEY=VALUE": true}}
// or, as older clients send them, {"label": ["KEY=VALUE"]}.
func decodeFilters(raw string) (map[string]map[string]bool, error) {
	filters := map[string]map[string]bool{}
	if raw == "" {
		return filters, nil
	}

	err := json.Unmarshal([]byte(raw), &filters)
	if err == nil {
		return filters, nil
	}

	var lists map[string][]string
	if json.Unmarshal([]byte(raw), &lists) != nil {
		return nil, fmt.Errorf("filters: %w", err)
	}

	for key, values := range lists {
		filters[key] = map[string]bool{}
		for _, value := range values {
			filters[key][value] = true
		}
	}

	return filters, nil
}

// scopeNamePattern lets a name filter, a regular expression, that ends a name with $ match the
// daemon's name for it, which ends with the namespace's: ^db$ becomes ^db(?:\.a)?$. A command
// that looks for its container with ^NAME$, as Testcontainers does, then finds it.
func (n *names) scopeNamePattern(pattern string) string {
	var scoped strings.Builder

	escaped := false

	for _, r := range pattern {
		if r == '$' && !escaped {
			scoped.WriteString("(?:" + regexp.QuoteMeta("."+n.namespace) + ")?")
		}

		escaped = r == '\\' && !escaped
		scoped.WriteRune(r)
	}

	return scoped.String()
}

// unscopeResponse translates the names in the daemon's answer to a request that lists, inspects
// or prunes containers, networks or volumes, creates a volume, or streams events, back to the
// names the commands gave.
func (n *names) unscopeResponse(response *http.Response) error {
	request := response.Request
	if request.Method == http.MethodGet && eventsPath.MatchString(path.Clean(request.URL.Path)) &&
		response.StatusCode/100 == 2 {
		response.Body = n.unscopeEvents(response.Body)
		return nil
	}

	edit := n.responseEdit(request)
	if edit == nil || response.StatusCode/100 != 2 {
		return nil
	}

	body, err := io.ReadAll(response.Body)
	response.Body.Close()

	if err != nil {
		return err
	}

	if edited, err := editJSON(body, edit); err == nil {
		body = edited
	}

	response.Body = io.NopCloser(bytes.NewReader(body))
	response.ContentLength = int64(len(body))
	response.TransferEncoding = nil
	response.Header.Set("Content-Length", strconv.Itoa(len(body)))

	return nil
}

// responseEdit is how to translate the names in the daemon's answer to `request`, or nil if it
// has none to translate.
func (n *names) responseEdit(request *http.Request) func(any) {
	// Cleans the path to match Docker API routes, not to read files.
	// nosemgrep: go.lang.security.filepath-clean-misuse.filepath-clean-misuse
	clean := versionPrefix.ReplaceAllString(path.Clean(request.URL.Path), "")
	get := request.Method == http.MethodGet

	switch {
	case get && clean == "/containers/json":
		return each(n.unscopeContainer)
	case get && clean == "/networks":
		return each(n.unscopeNetwork)
	case get && clean == "/volumes":
		return n.unscopeVolumes
	case clean == "/volumes/create":
		return n.unscopeVolume
	case clean == "/networks/prune":
		return n.unscopeDeleted("NetworksDeleted")
	case clean == "/volumes/prune":
		return n.unscopeDeleted("VolumesDeleted")
	}

	match := objectPath.FindStringSubmatch(clean)
	if !get || match == nil || slices.Contains(verbs, match[3]) {
		return nil
	}

	switch {
	case match[2] == "containers" && match[4] == "/json":
		return n.unscopeContainer
	case match[2] == "networks" && match[4] == "":
		return n.unscopeNetwork
	case match[2] == "volumes" && match[4] == "":
		return n.unscopeVolume
	}

	return nil
}

// eventReader translates the names in a stream of Docker's events as it's read, one event at a
// time, so each reaches the command as soon as the daemon sends it.
type eventReader struct {
	io.Closer

	// names translates the names.
	names *names

	// decoder reads the daemon's events.
	decoder *json.Decoder

	// pending is the end of the translated event that hasn't been read yet.
	pending []byte
}

// unscopeEvents translates the names in `body`, a stream of Docker's events, as it's read.
func (n *names) unscopeEvents(body io.ReadCloser) io.ReadCloser {
	decoder := json.NewDecoder(body)
	decoder.UseNumber()

	return &eventReader{Closer: body, names: n, decoder: decoder}
}

// Read reads the translated events.
func (e *eventReader) Read(p []byte) (int, error) {
	if len(e.pending) == 0 {
		var event any
		if err := e.decoder.Decode(&event); err != nil {
			return 0, err
		}

		e.names.unscopeEvent(event)

		var err error
		if e.pending, err = json.Marshal(event); err != nil {
			return 0, err
		}

		e.pending = append(e.pending, '\n')
	}

	read := copy(p, e.pending)
	e.pending = e.pending[read:]

	return read, nil
}

// unscopeEvent translates the name of an event's container, network or volume. A volume's ID is
// its name.
func (n *names) unscopeEvent(v any) {
	event, _ := v.(map[string]any)

	kind, _ := event["Type"].(string)
	if !slices.Contains(eventTypes, kind) {
		return
	}

	actor, _ := event["Actor"].(map[string]any)
	if attributes, ok := actor["Attributes"].(map[string]any); ok {
		n.unscopeKey(attributes, "name")
	}

	if kind == "volume" {
		n.unscopeKey(actor, "ID")
	}
}

// unscopeContainer translates a container's names, its networks' and its volumes'.
func (n *names) unscopeContainer(v any) {
	container, _ := v.(map[string]any)

	n.unscopeKey(container, "Name")
	n.unscopeList(container, "Names")

	if host, ok := container["HostConfig"].(map[string]any); ok {
		n.unscopeKey(host, "NetworkMode")
	}

	if settings, ok := container["NetworkSettings"].(map[string]any); ok {
		n.unscopeKeys(settings, "Networks")
	}

	if mounts, ok := container["Mounts"].([]any); ok {
		each(func(mount any) {
			m, _ := mount.(map[string]any)
			n.unscopeKey(m, "Name")
		})(mounts)
	}
}

// unscopeNetwork translates a network's name and its containers'.
func (n *names) unscopeNetwork(v any) {
	network, _ := v.(map[string]any)
	n.unscopeKey(network, "Name")

	if containers, ok := network["Containers"].(map[string]any); ok {
		for _, container := range containers {
			c, _ := container.(map[string]any)
			n.unscopeKey(c, "Name")
		}
	}
}

// unscopeVolumes translates the names of a list of volumes.
func (n *names) unscopeVolumes(v any) {
	list, _ := v.(map[string]any)
	each(n.unscopeVolume)(list["Volumes"])
}

// unscopeVolume translates a volume's name.
func (n *names) unscopeVolume(v any) {
	volume, _ := v.(map[string]any)
	n.unscopeKey(volume, "Name")
}

// unscopeKey translates the name that is the string member `key` of `m`, which may start with a
// slash, as a container's does.
func (n *names) unscopeKey(m map[string]any, key string) {
	if s, ok := m[key].(string); ok {
		m[key] = n.unscope(s)
	}
}

// unscopeDeleted translates the names in the list member `key` of a prune's answer, which lists
// what it deleted.
func (n *names) unscopeDeleted(key string) func(any) {
	return func(v any) {
		answer, _ := v.(map[string]any)
		n.unscopeList(answer, key)
	}
}

// unscopeList translates the names in the list member `key` of `m`.
func (n *names) unscopeList(m map[string]any, key string) {
	list, _ := m[key].([]any)
	for i, s := range list {
		if name, ok := s.(string); ok {
			list[i] = n.unscope(name)
		}
	}
}

// unscopeKeys translates the names that key the object member `key` of `m`.
func (n *names) unscopeKeys(m map[string]any, key string) {
	inner, ok := m[key].(map[string]any)
	if !ok {
		return
	}

	translated := make(map[string]any, len(inner))
	for name, value := range inner {
		translated[n.unscope(name)] = value
	}

	m[key] = translated
}

// each applies `edit` to each item of a list.
func each(edit func(any)) func(any) {
	return func(v any) {
		list, _ := v.([]any)
		for _, item := range list {
			edit(item)
		}
	}
}

// editJSON decodes `body`, edits it with `edit`, and encodes it again, keeping numbers as they are.
func editJSON(body []byte, edit func(any)) ([]byte, error) {
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.UseNumber()

	var v any
	if err := decoder.Decode(&v); err != nil {
		return nil, err
	}

	edit(v)

	return json.Marshal(v)
}
