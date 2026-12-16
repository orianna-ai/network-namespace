// Package dockerproxy gives a namespace its own view of a shared Docker daemon. It serves the
// Docker API inside the namespace and passes requests through, except that:
//
//   - Containers it creates are labelled with the namespace's name.
//   - Ports they publish on the host's wildcard or loopback addresses are published on the
//     namespace's own address instead, and forwarded to the same port on localhost inside. Two
//     namespaces can then both publish the same ports.
//   - It refuses requests that would publish ports anywhere else: another address, the host's
//     network, or a swarm service.
package dockerproxy

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"mime"
	"net"
	"net/http"
	"net/http/httputil"
	"net/netip"
	"net/url"
	"path"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/orianna-ai/network-namespace/internal/tcpproxy"
)

// Label is the label on each container, volume and network a namespace creates, set to the
// namespace's name.
const Label = "network-namespace.name"

var (
	createPath = regexp.MustCompile(`^(/v[0-9.]+)?/containers/create$`)
	labelPath  = regexp.MustCompile(`^(/v[0-9.]+)?/(networks|volumes)/create$`)
	buildPath  = regexp.MustCompile(`^(/v[0-9.]+)?/build$`)
	startPath  = regexp.MustCompile(`^(/v[0-9.]+)?/containers/([^/]+)/start$`)
	swarmPath  = regexp.MustCompile(
		`^(/v[0-9.]+)?/(swarm/init|swarm/join|services/create|services/[^/]+/update)$`,
	)
)

// Outbound carries ports inside the namespace to the host.
type Outbound interface {
	Add(port uint16, target netip.AddrPort, owner string) (tcpproxy.OutboundPort, error)
	RemoveOwner(owner string)
	List() []tcpproxy.OutboundPort
}

// Proxy is a Docker API proxy for one namespace.
type Proxy struct {
	// Name is the namespace's name, which labels the containers it creates.
	Name string

	// Address is the namespace's own address on the host, where its containers publish ports.
	Address netip.Addr

	// Upstream is the Docker daemon, as host:port.
	Upstream string

	// Outbound carries the ports of the namespace's containers to localhost inside. It outlives
	// the proxy, so a proxy that replaces this one keeps the forwards it made.
	Outbound Outbound

	// listener is where the proxy serves the Docker API.
	listener net.Listener

	// ctx is cancelled when the proxy closes.
	ctx context.Context

	// cancel cancels ctx.
	cancel context.CancelFunc

	// watching is done when watchEvents has returned.
	watching sync.WaitGroup
}

// Start serves the Docker API on `listener` until the proxy is closed. It forwards the ports of the
// namespace's running containers, and keeps forwarding them as they start and stop.
func (p *Proxy) Start(listener net.Listener) {
	p.listener = listener
	p.ctx, p.cancel = context.WithCancel(context.Background())

	reverse := httputil.NewSingleHostReverseProxy(&url.URL{Scheme: "http", Host: p.Upstream})
	reverse.FlushInterval = -1
	reverse.ModifyResponse = p.afterStart

	p.watching.Go(p.watchEvents)

	go func() {
		if err := http.Serve(listener, p.handler(reverse)); err != nil && p.ctx.Err() == nil {
			slog.Error("serve the Docker API", "err", err)
		}
	}()
}

func (p *Proxy) handler(reverse *httputil.ReverseProxy) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		clean := path.Clean(r.URL.Path)
		post := strings.EqualFold(r.Method, http.MethodPost)

		if post && swarmPath.MatchString(clean) {
			refuse(w, http.StatusForbidden, errors.New(
				"swarm isn't supported: a service publishes its ports on every address of the "+
					"host, not the namespace's own",
			))

			return
		}

		if post && createPath.MatchString(clean) {
			if err := p.rewriteCreate(r); err != nil {
				refuse(w, http.StatusBadRequest, err)
				return
			}
		}

		if post && labelPath.MatchString(clean) {
			if err := rewriteRequest(r, p.labelBody); err != nil {
				refuse(w, http.StatusBadRequest, err)
				return
			}
		}

		if post && buildPath.MatchString(clean) {
			if err := p.checkBuild(r); err != nil {
				refuse(w, http.StatusBadRequest, err)
				return
			}
		}

		if r.Header.Get("Upgrade") != "" {
			p.tunnel(w, r)
			return
		}

		reverse.ServeHTTP(w, r)
	})
}

// refuse answers a request with `err`, as the Docker daemon answers errors.
func refuse(w http.ResponseWriter, status int, err error) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"message": "network-namespace: " + err.Error()})
}

// tunnel passes an upgraded request (attach, exec, BuildKit's session) through, and once the daemon
// switches protocols, the bytes either way. ReverseProxy's own upgrade handling re-serializes the
// daemon's 101 with a Content-Length of 0, which the Docker CLI reads as an empty body, so attach
// and exec hang. A request the daemon doesn't upgrade gets its response, and nothing more goes to
// the daemon on its connection, so every request is one the proxy has seen.
func (p *Proxy) tunnel(w http.ResponseWriter, r *http.Request) {
	upstream, err := net.Dial("tcp", p.Upstream)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	defer upstream.Close()

	if err := r.Write(upstream); err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}

	reader := bufio.NewReader(upstream)

	response, err := http.ReadResponse(reader, r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	defer response.Body.Close()

	if response.StatusCode != http.StatusSwitchingProtocols {
		maps.Copy(w.Header(), response.Header)

		w.WriteHeader(response.StatusCode)
		_, _ = io.Copy(w, response.Body)

		return
	}

	hijacker, ok := w.(http.Hijacker)
	if !ok {
		http.Error(w, "the connection can't be taken over", http.StatusInternalServerError)
		return
	}

	client, buffered, err := hijacker.Hijack()
	if err != nil {
		return
	}
	defer client.Close()

	_, err = fmt.Fprintf(client, "HTTP/%d.%d %s\r\n", response.ProtoMajor, response.ProtoMinor,
		response.Status)
	if err == nil {
		err = response.Header.Write(client)
	}

	if err == nil {
		_, err = io.WriteString(client, "\r\n")
	}

	if err != nil {
		return
	}

	pipe(client, buffered.Reader, upstream, reader)
}

func (p *Proxy) rewriteCreate(r *http.Request) error {
	if err := rewriteRequest(r, p.rewriteBody); err != nil {
		return err
	}

	body, _ := io.ReadAll(r.Body)
	r.Body = io.NopCloser(bytes.NewReader(body))

	for _, name := range namedVolumes(body) {
		if err := p.createVolume(name); err != nil {
			return fmt.Errorf("create volume %s: %w", name, err)
		}
	}

	return nil
}

// rewriteRequest replaces `r`'s body with what `rewrite` makes of it.
func rewriteRequest(r *http.Request, rewrite func([]byte) ([]byte, error)) error {
	body, err := io.ReadAll(r.Body)
	r.Body.Close()

	if err != nil {
		return err
	}

	body, err = rewrite(body)
	if err != nil {
		return err
	}

	r.Body = io.NopCloser(bytes.NewReader(body))
	r.ContentLength = int64(len(body))
	r.Header.Set("Content-Length", strconv.Itoa(len(body)))
	r.TransferEncoding = nil

	return nil
}

// labelBody labels a network or volume create request's body with the namespace's name.
func (p *Proxy) labelBody(body []byte) ([]byte, error) {
	object, err := decodeObject(body)
	if err != nil {
		return nil, err
	}

	if err := p.label(object); err != nil {
		return nil, err
	}

	return json.Marshal(object)
}

// binding is where a container port is published on the host.
type binding struct {
	// HostIP is the host address, every address if empty.
	HostIP string `json:"HostIp"`

	// HostPort is the host port, or range of ports, a free one if empty.
	HostPort string `json:"HostPort"`
}

// rewriteBody rewrites a container create request's body. It labels the container with the
// namespace's name, publishes every port bound to a wildcard or loopback address on the namespace's
// address instead, including the ports -P would publish, and leaves the rest of the body as it is.
// It refuses ports bound to any other address, the host's network, and another namespace's
// container's network.
func (p *Proxy) rewriteBody(body []byte) ([]byte, error) {
	create, err := decodeObject(body)
	if err != nil {
		return nil, err
	}

	hostKey, hostRaw := member(create, "HostConfig")

	host := map[string]json.RawMessage{}
	if hostRaw != nil {
		if host, err = decodeObject(hostRaw); err != nil {
			return nil, fmt.Errorf("HostConfig: %w", err)
		}
	}

	if err := p.checkNetworkMode(host); err != nil {
		return nil, err
	}

	bindingsKey, bindingsRaw := member(host, "PortBindings")

	bindings, err := decodeBindings(bindingsRaw)
	if err != nil {
		return nil, fmt.Errorf("PortBindings: %w", err)
	}

	if err := p.publishAll(create, host, bindings); err != nil {
		return nil, err
	}

	for port, list := range bindings {
		if bindings[port], err = p.rewriteBindings(list); err != nil {
			return nil, fmt.Errorf("port %s: %w", port, err)
		}
	}

	if len(bindings) > 0 {
		if host[cmp.Or(bindingsKey, "PortBindings")], err = json.Marshal(bindings); err != nil {
			return nil, err
		}
	}

	if err := p.labelMounts(host); err != nil {
		return nil, err
	}

	if hostRaw != nil || len(bindings) > 0 {
		if create[cmp.Or(hostKey, "HostConfig")], err = json.Marshal(host); err != nil {
			return nil, err
		}
	}

	if err := p.label(create); err != nil {
		return nil, err
	}

	return json.Marshal(create)
}

// labelMounts labels the volumes the container's mounts of type volume create with the namespace's
// name, through their VolumeOptions, so that the namespace removes them when it ends.
func (p *Proxy) labelMounts(host map[string]json.RawMessage) error {
	key, raw := member(host, "Mounts")
	if raw == nil {
		return nil
	}

	var mounts []map[string]json.RawMessage
	if err := json.Unmarshal(raw, &mounts); err != nil {
		return fmt.Errorf("mounts: %w", err)
	}

	for _, mount := range mounts {
		var kind string
		if _, raw := member(mount, "Type"); raw != nil {
			_ = json.Unmarshal(raw, &kind)
		}

		if kind != "volume" {
			continue
		}

		optionsKey, optionsRaw := member(mount, "VolumeOptions")
		options := map[string]json.RawMessage{}

		if optionsRaw != nil {
			var err error
			if options, err = decodeObject(optionsRaw); err != nil {
				return fmt.Errorf("VolumeOptions: %w", err)
			}
		}

		if err := p.label(options); err != nil {
			return err
		}

		var err error
		if mount[cmp.Or(optionsKey, "VolumeOptions")], err = json.Marshal(options); err != nil {
			return err
		}
	}

	var err error

	host[key], err = json.Marshal(mounts)

	return err
}

// namedVolumes lists the named volumes a container create request's binds mount, as NAME:PATH.
// Docker creates those that don't exist, unlabelled.
func namedVolumes(body []byte) []string {
	var create struct {
		HostConfig struct {
			Binds []string
		}
	}

	if json.Unmarshal(body, &create) != nil {
		return nil
	}

	var names []string

	for _, bind := range create.HostConfig.Binds {
		source, _, found := strings.Cut(bind, ":")
		if found && source != "" && !strings.ContainsAny(source[:1], "/.~") {
			names = append(names, source)
		}
	}

	return names
}

// checkNetworkMode refuses the host's network, which has the host's ports, and the network of a
// container another namespace created, which has that namespace's.
func (p *Proxy) checkNetworkMode(host map[string]json.RawMessage) error {
	_, raw := member(host, "NetworkMode")
	if raw == nil {
		return nil
	}

	var mode string
	if err := json.Unmarshal(raw, &mode); err != nil {
		return fmt.Errorf("NetworkMode: %w", err)
	}

	return p.checkNetwork(mode)
}

// checkBuild refuses a build whose steps would run on the host's network, or on the network of a
// container another namespace created. Docker reads the build's network mode from the query, and
// from the body too if it's a form, so every value in both is checked.
func (p *Proxy) checkBuild(r *http.Request) error {
	form, err := buildForm(r)
	if err != nil {
		return fmt.Errorf("build options: %w", err)
	}

	for _, mode := range form["networkmode"] {
		if err := p.checkNetwork(mode); err != nil {
			return err
		}
	}

	return nil
}

// buildForm is a build request's options: its query, and its body if that's a form, which it
// reads and puts back for the daemon.
func buildForm(r *http.Request) (url.Values, error) {
	form := r.URL.Query()

	mediaType, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if mediaType != "application/x-www-form-urlencoded" {
		return form, nil
	}

	body, err := io.ReadAll(r.Body)
	r.Body.Close()

	if err != nil {
		return nil, err
	}

	r.Body = io.NopCloser(bytes.NewReader(body))

	posted, err := url.ParseQuery(string(body))
	if err != nil {
		return nil, err
	}

	for key, values := range posted {
		form[key] = append(form[key], values...)
	}

	return form, nil
}

// checkNetwork refuses the network mode `mode` if it's the host's network, which has the host's
// ports, or the network of a container another namespace created, which has that namespace's.
func (p *Proxy) checkNetwork(mode string) error {
	if strings.EqualFold(mode, "host") {
		return fmt.Errorf(
			"network mode %s isn't supported: it can use every port of the host, not only the "+
				"namespace's own",
			mode,
		)
	}

	id, ok := strings.CutPrefix(mode, "container:")
	if !ok {
		return nil
	}

	owner, err := p.containerOwner(id)
	if err != nil {
		return fmt.Errorf("network mode %s: %w", mode, err)
	}

	if owner != p.Name {
		return fmt.Errorf(
			"network mode %s isn't supported: container %s wasn't created in this namespace",
			mode,
			id,
		)
	}

	return nil
}

// publishAll binds the ports -P publishes, the image's and the request's exposed ports, to
// the wildcard address, and turns -P off, so the daemon publishes no ports the proxy hasn't seen.
func (p *Proxy) publishAll(
	create, host map[string]json.RawMessage,
	bindings map[string][]*binding,
) error {
	key, raw := member(host, "PublishAllPorts")

	var publishAll bool
	if raw != nil {
		if err := json.Unmarshal(raw, &publishAll); err != nil {
			return fmt.Errorf("PublishAllPorts: %w", err)
		}
	}

	if !publishAll {
		return nil
	}

	var image string
	if _, raw := member(create, "Image"); raw != nil {
		_ = json.Unmarshal(raw, &image)
	}

	var exposed map[string]json.RawMessage
	if _, raw := member(create, "ExposedPorts"); raw != nil {
		_ = json.Unmarshal(raw, &exposed)
	}

	ports := p.imagePorts(image)
	for port := range exposed {
		ports = append(ports, port)
	}

	for _, port := range ports {
		if _, ok := bindings[port]; !ok {
			bindings[port] = []*binding{{}}
		}
	}

	host[key] = json.RawMessage("false")

	return nil
}

// rewriteBindings moves bindings on wildcard and loopback addresses to the namespace's address,
// refuses bindings on any other address, and leaves out bindings that end up the same.
func (p *Proxy) rewriteBindings(list []*binding) ([]*binding, error) {
	var rewritten []*binding

	seen := map[binding]bool{}

	for _, b := range list {
		if b == nil {
			continue
		}

		if b.HostIP != "" {
			ip, err := netip.ParseAddr(b.HostIP)
			if err != nil {
				return nil, fmt.Errorf("host address %q: %w", b.HostIP, err)
			}

			ip = ip.Unmap()
			if !ip.IsLoopback() && !ip.IsUnspecified() && ip != p.Address {
				return nil, fmt.Errorf(
					"can't publish on %s: publish on %s, a loopback address or every address",
					b.HostIP,
					p.Address,
				)
			}
		}

		b.HostIP = p.Address.String()
		if !seen[*b] {
			seen[*b] = true

			rewritten = append(rewritten, b)
		}
	}

	return rewritten, nil
}

// label labels the container with the namespace's name.
func (p *Proxy) label(create map[string]json.RawMessage) error {
	key, raw := member(create, "Labels")

	labels := map[string]string{}
	if raw != nil {
		if err := json.Unmarshal(raw, &labels); err != nil {
			return fmt.Errorf("labels: %w", err)
		}
	}

	if labels == nil {
		labels = map[string]string{}
	}

	labels[Label] = p.Name

	var err error

	create[cmp.Or(key, "Labels")], err = json.Marshal(labels)

	return err
}

// decodeBindings decodes HostConfig.PortBindings, which is null if `raw` is nil. Each binding's
// keys are first checked to be distinct, so that it then decodes as Docker decodes it.
func decodeBindings(raw json.RawMessage) (map[string][]*binding, error) {
	bindings := map[string][]*binding{}
	if raw == nil {
		return bindings, nil
	}

	ports, err := decodeObject(raw)
	if err != nil {
		return nil, err
	}

	for port, raw := range ports {
		var list []json.RawMessage
		if err := json.Unmarshal(raw, &list); err != nil {
			return nil, fmt.Errorf("port %s: %w", port, err)
		}

		bindings[port] = []*binding{}

		for _, raw := range list {
			if string(raw) == "null" {
				continue
			}

			if _, err := decodeObject(raw); err != nil {
				return nil, fmt.Errorf("port %s: %w", port, err)
			}

			var b binding
			if err := json.Unmarshal(raw, &b); err != nil {
				return nil, fmt.Errorf("port %s: %w", port, err)
			}

			bindings[port] = append(bindings[port], &b)
		}
	}

	return bindings, nil
}

// decodeObject decodes a JSON object. Docker matches keys to fields regardless of case, so it
// refuses an object with two keys that differ only in case: the proxy might read one and Docker
// the other.
func decodeObject(data []byte) (map[string]json.RawMessage, error) {
	decoder := json.NewDecoder(bytes.NewReader(data))

	if token, err := decoder.Token(); err != nil || token != json.Delim('{') {
		return nil, fmt.Errorf("not a JSON object: %.40s", data)
	}

	object := map[string]json.RawMessage{}
	keys := map[string]string{}

	for decoder.More() {
		token, err := decoder.Token()
		if err != nil {
			return nil, err
		}

		key, _ := token.(string)
		if previous, ok := keys[fold(key)]; ok {
			return nil, fmt.Errorf("keys %q and %q are the same key to Docker", previous, key)
		}

		keys[fold(key)] = key

		var value json.RawMessage
		if err := decoder.Decode(&value); err != nil {
			return nil, err
		}

		object[key] = value
	}

	if _, err := decoder.Token(); err != nil {
		return nil, err
	}

	return object, nil
}

// member finds the key that matches `name` the way Docker matches keys to fields, and its value,
// or nil if it's missing or null.
func member(object map[string]json.RawMessage, name string) (string, json.RawMessage) {
	for key, value := range object {
		if fold(key) == fold(name) {
			if string(value) == "null" {
				return key, nil
			}

			return key, value
		}
	}

	return "", nil
}

// fold folds `key`'s case as encoding/json does to match keys to fields.
func fold(key string) string {
	return strings.Map(func(r rune) rune { return unicode.ToUpper(unicode.ToLower(r)) }, key)
}

func (p *Proxy) imagePorts(image string) []string {
	var inspect struct {
		Config struct{ ExposedPorts map[string]json.RawMessage }
	}
	if err := p.get("/images/"+url.PathEscape(image)+"/json", &inspect); err != nil {
		slog.Warn("inspect image", "image", image, "err", err)
	}

	var ports []string
	for port := range inspect.Config.ExposedPorts {
		ports = append(ports, port)
	}

	return ports
}

// containerOwner is the name of the namespace that created a container, or "" if none did.
func (p *Proxy) containerOwner(id string) (string, error) {
	var inspect struct {
		Config struct{ Labels map[string]string }
	}
	if err := p.get("/containers/"+url.PathEscape(id)+"/json", &inspect); err != nil {
		return "", err
	}

	return inspect.Config.Labels[Label], nil
}

// afterStart forwards a container's ports before its start returns, so a boot can connect to
// them as soon as docker run or compose up does.
func (p *Proxy) afterStart(response *http.Response) error {
	match := startPath.FindStringSubmatch(path.Clean(response.Request.URL.Path))
	if match != nil && strings.EqualFold(response.Request.Method, http.MethodPost) &&
		response.StatusCode/100 == 2 {
		p.forwardContainer(match[2])
	}

	return nil
}

// forwardContainer forwards the TCP ports a container of the namespace's publishes on its
// address. A port it can't forward is logged.
func (p *Proxy) forwardContainer(id string) {
	var inspect struct {
		ID     string `json:"Id"`
		Config struct {
			Labels map[string]string
		}
		NetworkSettings struct {
			Ports map[string][]binding
		}
	}
	if err := p.get("/containers/"+url.PathEscape(id)+"/json", &inspect); err != nil {
		slog.Warn("inspect container", "container", id, "err", err)
		return
	}

	if inspect.Config.Labels[Label] != p.Name || p.ctx.Err() != nil {
		return
	}

	for port, bindings := range inspect.NetworkSettings.Ports {
		if !strings.HasSuffix(port, "/tcp") {
			continue
		}

		for _, binding := range bindings {
			n, err := strconv.ParseUint(binding.HostPort, 10, 16)
			if err != nil || binding.HostIP != p.Address.String() {
				continue
			}

			target := netip.AddrPortFrom(p.Address, uint16(n))
			if _, err := p.Outbound.Add(uint16(n), target, inspect.ID); err != nil {
				slog.Warn(
					"forward a container's port",
					"container", inspect.ID,
					"port", n,
					"err", err,
				)
			}
		}
	}
}

// filters is the Docker API filter for the namespace's containers, with `more` filters.
func (p *Proxy) filters(more map[string][]string) string {
	filters := map[string][]string{"label": {Label + "=" + p.Name}}
	maps.Copy(filters, more)

	encoded, _ := json.Marshal(filters)

	return url.QueryEscape(string(encoded))
}

// sync forwards the ports of every running container of the namespace's, and closes the forwards
// of containers that stopped. A container missing from the list that runs all the same started
// since, and has forwarded its own ports, so its forwards stay.
func (p *Proxy) sync() {
	var containers []struct {
		ID string `json:"Id"`
	}
	if err := p.get("/containers/json?filters="+p.filters(nil), &containers); err != nil {
		slog.Warn("list containers", "err", err)
		return
	}

	checked := map[string]bool{}

	for _, container := range containers {
		checked[container.ID] = true
		p.forwardContainer(container.ID)
	}

	for _, port := range p.Outbound.List() {
		if checked[port.Owner] {
			continue
		}

		checked[port.Owner] = true

		var inspect struct {
			State struct{ Running bool }
		}

		if p.get("/containers/"+url.PathEscape(port.Owner)+"/json", &inspect) != nil ||
			!inspect.State.Running {
			p.Outbound.RemoveOwner(port.Owner)
		}
	}
}

// watchEvents keeps forwards in step with the namespace's containers the boot didn't start through
// this proxy's start call (a restart policy, docker restart), and closes them when their container
// stops. Each time it connects to the daemon's events, it syncs with every running container, so
// it misses nothing while it was away, such as the daemon restarting.
func (p *Proxy) watchEvents() {
	for p.ctx.Err() == nil {
		request, err := p.eventsRequest()
		if err != nil {
			slog.Error("watch Docker's events", "err", err)
			return
		}

		p.followEvents(request)

		select {
		case <-p.ctx.Done():
		case <-time.After(time.Second):
		}
	}
}

// eventsRequest is a request for the daemon's start, die and destroy events of the namespace's
// containers.
func (p *Proxy) eventsRequest() (*http.Request, error) {
	filters := p.filters(map[string][]string{
		"type":  {"container"},
		"event": {"start", "die", "destroy"},
	})

	return http.NewRequestWithContext(
		p.ctx,
		http.MethodGet,
		"http://"+p.Upstream+"/events?filters="+filters,
		nil,
	)
}

// followEvents sends `request` for the daemon's events, syncs with every running container once
// the daemon answers, and follows the events until the connection ends.
func (p *Proxy) followEvents(request *http.Request) {
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		return
	}
	defer response.Body.Close()

	if response.StatusCode == http.StatusOK {
		p.sync()
		p.readEvents(response.Body)
	}
}

// readEvents follows the daemon's container events until they end.
func (p *Proxy) readEvents(events io.Reader) {
	scanner := bufio.NewScanner(events)
	for scanner.Scan() {
		var event struct {
			Action string
			Actor  struct{ ID string }
		}
		if json.Unmarshal(scanner.Bytes(), &event) != nil {
			continue
		}

		if p.ctx.Err() != nil {
			return
		}

		if event.Action == "start" {
			p.forwardContainer(event.Actor.ID)
		} else {
			p.Outbound.RemoveOwner(event.Actor.ID)
		}
	}
}

// Close stops serving, and returns once the proxy has stopped changing forwards. The ports it
// forwarded stay open until whoever owns Outbound closes them.
func (p *Proxy) Close() {
	p.cancel()
	_ = p.listener.Close()
	p.watching.Wait()
}

// upstreamClient makes the proxy's own calls to the Docker daemon, so one that hangs can't hold up
// a container's start forever.
var upstreamClient = &http.Client{Timeout: 30 * time.Second}

func (p *Proxy) get(path string, v any) error {
	return p.call(p.ctx, http.MethodGet, path, nil, v)
}

// pipe copies between client and upstream, reading each through its reader, which may hold what
// it already buffered.
func pipe(client net.Conn, clientReader io.Reader, upstream net.Conn, upstreamReader io.Reader) {
	done := make(chan struct{}, 2)

	go func() {
		_, _ = io.Copy(upstream, clientReader)
		closeWrite(upstream)

		done <- struct{}{}
	}()
	go func() {
		_, _ = io.Copy(client, upstreamReader)
		closeWrite(client)

		done <- struct{}{}
	}()

	<-done
	<-done
}

func closeWrite(conn net.Conn) {
	if tcp, ok := conn.(*net.TCPConn); ok {
		_ = tcp.CloseWrite()
	}
}
