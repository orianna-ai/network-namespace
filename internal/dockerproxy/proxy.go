//go:build linux

// Package dockerproxy gives a namespace its own view of a shared Docker daemon. It serves the
// Docker API inside the namespace and passes requests through, except that:
//
//   - Containers, volumes and networks it creates are labelled with the namespace's name, as are
//     the volumes a container's binds and mounts create.
//   - Ports containers publish on the host's wildcard or loopback addresses are published on the
//     namespace's own address instead, and forwarded to the same port on localhost inside. Two
//     namespaces can then both publish the same ports.
//   - Container, network and volume names are the namespace's own: see names.
//   - It refuses requests that would publish ports anywhere else: another address, a swarm
//     service, or a container or build on the host's network or on the network of a container
//     another namespace created.
//
// Remove removes everything labelled with the namespace's name, as the namespace ends or its route
// to Docker goes.
package dockerproxy

import (
	"bufio"
	"bytes"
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

	"github.com/orianna-ai/network-namespace/internal/api"
	"github.com/orianna-ai/network-namespace/internal/tcpproxy"
)

// Label is the label on each container, volume and network a namespace creates, set to the
// namespace's name.
const Label = "network-namespace.name"

// The paths of the Docker API calls the proxy checks or rewrites, with or without a version.
var (
	// containerCreatePath creates a container.
	containerCreatePath = regexp.MustCompile(`^(/v[0-9.]+)?/containers/create$`)

	// volumeOrNetworkCreatePath creates a network or a volume.
	volumeOrNetworkCreatePath = regexp.MustCompile(`^(/v[0-9.]+)?/(networks|volumes)/create$`)

	// buildPath builds an image.
	buildPath = regexp.MustCompile(`^(/v[0-9.]+)?/build$`)

	// startPath starts a container, whose ID or name it captures.
	startPath = regexp.MustCompile(`^(/v[0-9.]+)?/containers/([^/]+)/start$`)

	// swarmPath sets up swarm, or creates or updates a service.
	swarmPath = regexp.MustCompile(
		`^(/v[0-9.]+)?/(swarm/init|swarm/join|services/create|services/[^/]+/update)$`,
	)
)

// Outbound carries ports inside the namespace to the host.
type Outbound interface {
	// Add carries `port` inside to `target` on the host, for the container `owner`.
	Add(port uint16, target netip.AddrPort, owner string) error

	// RemoveOwner closes the ports carried for the container `owner`.
	RemoveOwner(owner string)

	// Owners lists the containers whose ports are carried.
	Owners() []string
}

// Proxy is a Docker API proxy for one namespace. It expects JSON keys in Docker's canonical case,
// as the Docker CLI, Compose and the SDKs send them.
type Proxy struct {
	// namespace is the namespace's name, which labels the containers, volumes and networks it
	// creates.
	namespace string

	// externalIP is the namespace's own address on the host, where its containers publish ports.
	externalIP netip.Addr

	// names translates the container, network and volume names the namespace's commands give.
	names *names

	// outbound carries the ports of the namespace's containers to localhost inside. It outlives
	// the proxy, so a proxy that replaces this one keeps the forwards it made.
	outbound Outbound

	// network is the network of the Docker daemon's address: unix or tcp.
	network string

	// address is the Docker daemon's address.
	address string

	// transport carries requests to the Docker daemon.
	transport *http.Transport

	// listener is where the proxy serves the Docker API.
	listener net.Listener

	// server serves the Docker API.
	server *http.Server

	// ctx is cancelled when the proxy closes.
	ctx context.Context

	// cancel cancels ctx.
	cancel context.CancelFunc

	// watching is done when watchEvents has returned.
	watching sync.WaitGroup
}

// New returns the Docker API proxy of the namespace `namespace`, in front of the Docker daemon
// `dockerHost`, which DOCKER_HOST names: unix:///PATH or tcp://HOST:PORT. The namespace's
// containers publish their ports on `externalIP`, and `outbound` carries them to localhost inside.
func New(
	namespace string,
	externalIP netip.Addr,
	dockerHost string,
	outbound Outbound,
) (*Proxy, error) {
	network, address, err := api.ParseDockerHost(dockerHost)
	if err != nil {
		return nil, err
	}

	p := &Proxy{
		namespace:  namespace,
		externalIP: externalIP,
		outbound:   outbound,
		network:    network,
		address:    address,
	}
	p.names = &names{namespace: namespace, get: p.get}
	p.ctx, p.cancel = context.WithCancel(context.Background())
	p.transport = &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return p.dial(ctx)
		},
	}

	return p, nil
}

// Start serves the Docker API on `listener` until the proxy is closed. It forwards the ports of the
// namespace's running containers, and keeps forwarding them as they start and stop.
func (p *Proxy) Start(listener net.Listener) {
	p.listener = listener

	reverse := httputil.NewSingleHostReverseProxy(&url.URL{Scheme: "http", Host: daemonHost})
	reverse.Transport = p.transport
	reverse.FlushInterval = -1
	reverse.ModifyResponse = func(response *http.Response) error {
		if err := p.names.unscopeResponse(response); err != nil {
			return err
		}

		return p.afterStart(response)
	}
	reverse.ErrorHandler = func(w http.ResponseWriter, r *http.Request, err error) {
		slog.Warn("pass a request to Docker", "path", r.URL.Path, "err", err)
		refuse(w, http.StatusBadGateway, err)
	}

	p.server = &http.Server{
		Handler:           p.handler(reverse),
		BaseContext:       func(net.Listener) context.Context { return p.ctx },
		ErrorLog:          slog.NewLogLogger(slog.Default().Handler(), slog.LevelError),
		ReadHeaderTimeout: requestTimeout,
		IdleTimeout:       requestTimeout,
	}

	p.watching.Go(p.watchEvents)

	go func() {
		if err := p.server.Serve(listener); !errors.Is(err, http.ErrServerClosed) {
			slog.Error("serve the Docker API", "err", err)
		}
	}()
}

// handler serves the Docker API through `reverse`: it translates names, refuses swarm, rewrites
// container creates and checks builds before they pass, and tunnels upgraded connections.
func (p *Proxy) handler(reverse *httputil.ReverseProxy) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := p.names.scopeRequest(r); err != nil {
			refuse(w, http.StatusBadRequest, err)
			return
		}

		clean := r.URL.Path
		post := r.Method == http.MethodPost

		if post && swarmPath.MatchString(clean) {
			refuse(w, http.StatusForbidden, errors.New(
				"swarm isn't supported: a service publishes its ports on every address of the "+
					"host, not the namespace's own",
			))

			return
		}

		if post && containerCreatePath.MatchString(clean) {
			if err := p.rewriteCreate(r); err != nil {
				refuse(w, http.StatusBadRequest, err)
				return
			}
		}

		if post && volumeOrNetworkCreatePath.MatchString(clean) {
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

// Close stops serving, ends the requests in flight and the connections tunneled, and returns once
// the proxy has stopped changing forwards. It closes the listener itself, as Shutdown misses one
// that Serve hasn't begun to accept on yet. The ports it forwarded stay open until whoever owns
// Outbound closes them.
func (p *Proxy) Close() {
	p.cancel()
	_ = p.listener.Close()

	ctx, cancel := context.WithTimeout(context.Background(), daemonTimeout)
	defer cancel()

	if p.server.Shutdown(ctx) != nil {
		_ = p.server.Close()
	}

	p.watching.Wait()
}

// Discard drops a proxy that was never started, closing the idle connections to the Docker daemon
// its own calls left open, as nothing else would.
func (p *Proxy) Discard() {
	p.transport.CloseIdleConnections()
}

// daemonHost is the host in the URLs of requests to the Docker daemon, which its transport
// ignores.
const daemonHost = "docker"

// requestTimeout is how long a command inside has to send a request's header once it connects,
// and how long a connection may sit idle between requests, so one that sends nothing doesn't hold
// its connection forever.
var requestTimeout = 10 * time.Second

// daemonTimeout bounds the proxy's own calls to the Docker daemon, so one that hangs can't hold up
// a container's start forever.
const daemonTimeout = 30 * time.Second

// dial connects to the Docker daemon.
func (p *Proxy) dial(ctx context.Context) (net.Conn, error) {
	var dialer net.Dialer

	return dialer.DialContext(ctx, p.network, p.address)
}

// get calls the Docker daemon's GET `path`, and decodes its JSON answer into `v`.
func (p *Proxy) get(path string, v any) error {
	return p.call(p.ctx, http.MethodGet, path, nil, v)
}

// filters is the Docker API filter for the namespace's containers, with `more` filters.
func (p *Proxy) filters(more map[string][]string) string {
	filters := map[string][]string{"label": {Label + "=" + p.namespace}}
	maps.Copy(filters, more)

	encoded, _ := json.Marshal(filters)

	return url.QueryEscape(string(encoded))
}

// call sends `body` with `method` to `path` on the Docker daemon, and decodes its answer into `v`
// unless `v` is nil.
func (p *Proxy) call(ctx context.Context, method, path string, body io.Reader, v any) error {
	ctx, cancel := context.WithTimeout(ctx, daemonTimeout)
	defer cancel()

	request, err := http.NewRequestWithContext(ctx, method, "http://"+daemonHost+path, body)
	if err != nil {
		return err
	}

	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}

	response, err := p.transport.RoundTrip(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()

	if response.StatusCode/100 != 2 {
		message, _ := io.ReadAll(io.LimitReader(response.Body, 1024))
		return errors.New(response.Status + ": " + strings.TrimSpace(string(message)))
	}

	if v == nil {
		return nil
	}

	return json.NewDecoder(response.Body).Decode(v)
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

// rewriteCreate rewrites the body of the container create request `r` with rewriteCreateBody, and
// creates the named volumes its binds mount, labelled.
func (p *Proxy) rewriteCreate(r *http.Request) error {
	return rewriteRequest(r, func(body []byte) ([]byte, error) {
		rewritten, err := p.rewriteCreateBody(body)
		if err != nil {
			return nil, err
		}

		for _, name := range namedVolumes(rewritten) {
			if err := p.createVolume(name); err != nil {
				return nil, fmt.Errorf("create volume %s: %w", name, err)
			}
		}

		return rewritten, nil
	})
}

// maxBody is the largest request body the proxy reads to rewrite.
const maxBody = 16 << 20

// rewriteRequest replaces `r`'s body with what `rewrite` makes of it. A body over maxBody is an
// error, so a command inside can't make the proxy hold one of any size.
func rewriteRequest(r *http.Request, rewrite func([]byte) ([]byte, error)) error {
	body, err := io.ReadAll(http.MaxBytesReader(nil, r.Body, maxBody))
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

// rewriteCreateBody rewrites a container create request's body. It labels the container with the
// namespace's name, publishes every port bound to a wildcard or loopback address on the namespace's
// address instead, including the ports -P would publish, and leaves the rest of the body as it is.
// It refuses ports bound to any other address, the host's network, and another namespace's
// container's network.
func (p *Proxy) rewriteCreateBody(body []byte) ([]byte, error) {
	create, err := decodeObject(body)
	if err != nil {
		return nil, err
	}

	host := map[string]json.RawMessage{}
	if err := decodeMember(create, "HostConfig", &host); err != nil {
		return nil, err
	}

	if err := p.checkNetworkMode(host); err != nil {
		return nil, err
	}

	bindings := map[string][]*binding{}
	if err := decodeMember(host, "PortBindings", &bindings); err != nil {
		return nil, err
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
		if err := setMember(host, "PortBindings", bindings); err != nil {
			return nil, err
		}
	}

	if err := p.labelMounts(host); err != nil {
		return nil, err
	}

	if member(create, "HostConfig") != nil {
		if err := setMember(create, "HostConfig", host); err != nil {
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
	var mounts []map[string]json.RawMessage
	if err := decodeMember(host, "Mounts", &mounts); err != nil || mounts == nil {
		return err
	}

	for _, mount := range mounts {
		if err := p.labelMount(mount); err != nil {
			return err
		}
	}

	return setMember(host, "Mounts", mounts)
}

// labelMount labels the volume `mount` creates with the namespace's name, through its
// VolumeOptions, if it's a mount of type volume.
func (p *Proxy) labelMount(mount map[string]json.RawMessage) error {
	var kind string
	if decodeMember(mount, "Type", &kind) != nil || kind != "volume" {
		return nil
	}

	options := map[string]json.RawMessage{}
	if err := decodeMember(mount, "VolumeOptions", &options); err != nil {
		return err
	}

	if err := p.label(options); err != nil {
		return err
	}

	return setMember(mount, "VolumeOptions", options)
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
	var mode string
	if err := decodeMember(host, "NetworkMode", &mode); err != nil {
		return err
	}

	return p.checkNetwork(mode)
}

// publishAll binds the ports -P publishes, the image's and the request's exposed ports, to
// the wildcard address, and turns -P off, so the daemon publishes no ports the proxy hasn't seen.
func (p *Proxy) publishAll(
	create, host map[string]json.RawMessage,
	bindings map[string][]*binding,
) error {
	var publishAll bool
	if err := decodeMember(host, "PublishAllPorts", &publishAll); err != nil || !publishAll {
		return err
	}

	var (
		image   string
		exposed map[string]json.RawMessage
	)

	_ = decodeMember(create, "Image", &image)
	_ = decodeMember(create, "ExposedPorts", &exposed)

	ports := p.imagePorts(image)
	for port := range exposed {
		ports = append(ports, port)
	}

	for _, port := range ports {
		if _, ok := bindings[port]; !ok {
			bindings[port] = []*binding{{}}
		}
	}

	host["PublishAllPorts"] = json.RawMessage("false")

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
			if !ip.IsLoopback() && !ip.IsUnspecified() && ip != p.externalIP {
				return nil, fmt.Errorf(
					"can't publish on %s: publish on %s, a loopback address or every address",
					b.HostIP,
					p.externalIP,
				)
			}
		}

		b.HostIP = p.externalIP.String()
		if !seen[*b] {
			seen[*b] = true

			rewritten = append(rewritten, b)
		}
	}

	return rewritten, nil
}

// label labels `object`, a container, network or volume create request's body or a volume's
// options, with the namespace's name.
func (p *Proxy) label(object map[string]json.RawMessage) error {
	labels := map[string]string{}
	if err := decodeMember(object, "Labels", &labels); err != nil {
		return err
	}

	labels[Label] = p.namespace

	return setMember(object, "Labels", labels)
}

// decodeObject decodes a JSON object.
func decodeObject(data []byte) (map[string]json.RawMessage, error) {
	var object map[string]json.RawMessage
	if err := json.Unmarshal(data, &object); err != nil || object == nil {
		return nil, fmt.Errorf("not a JSON object: %.40s", data)
	}

	return object, nil
}

// member is the value of the key `name` in `object`, or nil if it's missing or null.
func member(object map[string]json.RawMessage, name string) json.RawMessage {
	if value := object[name]; string(value) != "null" {
		return value
	}

	return nil
}

// decodeMember decodes the value of the key `name` in `object` into `v`, and leaves `v` as it is
// if the key is missing or null.
func decodeMember(object map[string]json.RawMessage, name string, v any) error {
	raw := member(object, name)
	if raw == nil {
		return nil
	}

	if err := json.Unmarshal(raw, v); err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}

	return nil
}

// setMember sets the key `name` in `object` to `v` as JSON.
func setMember(object map[string]json.RawMessage, name string, v any) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}

	object[name] = raw

	return nil
}

// imagePorts are the ports `image` exposes, as "80/tcp", or none if it can't be inspected.
func (p *Proxy) imagePorts(image string) []string {
	var inspect struct {
		Config struct{ ExposedPorts map[string]json.RawMessage }
	}
	if err := p.get("/images/"+url.PathEscape(image)+"/json", &inspect); err != nil {
		slog.Warn("inspect image", "image", image, "err", err)
	}

	ports := make([]string, 0, len(inspect.Config.ExposedPorts))
	for port := range inspect.Config.ExposedPorts {
		ports = append(ports, port)
	}

	return ports
}

// createVolume creates the volume `name`, labelled with the namespace's name, unless it exists.
func (p *Proxy) createVolume(name string) error {
	labels := map[string]string{Label: p.namespace}

	body, err := json.Marshal(map[string]any{"Name": name, "Labels": labels})
	if err != nil {
		return err
	}

	return p.call(p.ctx, http.MethodPost, "/volumes/create", strings.NewReader(string(body)), nil)
}

// container is what the proxy reads of a container.
type container struct {
	// ID is the container's full ID.
	ID string

	// Labels are the container's labels.
	Labels map[string]string

	// Running is whether the container runs.
	Running bool

	// Ports are where the container publishes its ports, by its port, as "80/tcp".
	Ports map[string][]binding
}

// inspectContainer reads the container `id`, which is an ID or a name.
func (p *Proxy) inspectContainer(id string) (container, error) {
	var inspect struct {
		ID              string `json:"Id"`
		Config          struct{ Labels map[string]string }
		State           struct{ Running bool }
		NetworkSettings struct{ Ports map[string][]binding }
	}
	if err := p.get("/containers/"+url.PathEscape(id)+"/json", &inspect); err != nil {
		return container{}, err
	}

	return container{
		ID:      inspect.ID,
		Labels:  inspect.Config.Labels,
		Running: inspect.State.Running,
		Ports:   inspect.NetworkSettings.Ports,
	}, nil
}

// afterStart forwards a container's ports before its start returns, so a boot can connect to
// them as soon as docker run or compose up does.
func (p *Proxy) afterStart(response *http.Response) error {
	match := startPath.FindStringSubmatch(path.Clean(response.Request.URL.Path))
	if match != nil && response.Request.Method == http.MethodPost &&
		response.StatusCode/100 == 2 {
		p.forwardContainer(match[2])
	}

	return nil
}

// forwardContainer forwards the TCP ports a container of the namespace's publishes on its
// address. A port it can't forward is logged.
func (p *Proxy) forwardContainer(id string) {
	inspected, err := p.inspectContainer(id)
	if err != nil {
		slog.Warn("inspect container", "container", id, "err", err)
		return
	}

	if inspected.Labels[Label] != p.namespace || p.ctx.Err() != nil {
		return
	}

	for port, bindings := range inspected.Ports {
		if !strings.HasSuffix(port, "/tcp") {
			continue
		}

		for _, binding := range bindings {
			n, err := strconv.ParseUint(binding.HostPort, 10, 16)
			if err != nil || binding.HostIP != p.externalIP.String() {
				continue
			}

			target := netip.AddrPortFrom(p.externalIP, uint16(n))
			if err := p.outbound.Add(uint16(n), target, inspected.ID); err != nil {
				slog.Warn(
					"forward a container's port",
					"container", inspected.ID,
					"port", n,
					"err", err,
				)
			}
		}
	}
}

// syncForwards forwards the ports of every running container of the namespace's, and closes the
// forwards of containers that stopped. A container missing from the list that runs all the same
// started since, and has forwarded its own ports, so its forwards stay.
func (p *Proxy) syncForwards() {
	var containers []struct {
		ID string `json:"Id"`
	}
	if err := p.get("/containers/json?filters="+p.filters(nil), &containers); err != nil {
		slog.Warn("list containers", "err", err)
		return
	}

	checked := map[string]bool{}

	for _, listed := range containers {
		checked[listed.ID] = true
		p.forwardContainer(listed.ID)
	}

	for _, owner := range p.outbound.Owners() {
		if checked[owner] {
			continue
		}

		if inspected, err := p.inspectContainer(owner); err != nil || !inspected.Running {
			p.outbound.RemoveOwner(owner)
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
		"http://"+daemonHost+"/events?filters="+filters,
		nil,
	)
}

// followEvents sends `request` for the daemon's events, syncs with every running container once
// the daemon answers, and follows the events until the connection ends.
func (p *Proxy) followEvents(request *http.Request) {
	response, err := p.transport.RoundTrip(request)
	if err != nil {
		return
	}
	defer response.Body.Close()

	if response.StatusCode == http.StatusOK {
		p.syncForwards()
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
			p.outbound.RemoveOwner(event.Actor.ID)
		}
	}
}

// checkNetwork refuses the network mode `mode` if it's the host's network, which has the host's
// ports, or the network of a container another namespace created, which has that namespace's.
func (p *Proxy) checkNetwork(mode string) error {
	if mode == "host" {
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

	if owner != p.namespace {
		return fmt.Errorf(
			"network mode %s isn't supported: container %s wasn't created in this namespace",
			mode,
			id,
		)
	}

	return nil
}

// containerOwner is the name of the namespace that created a container, or "" if none did.
func (p *Proxy) containerOwner(id string) (string, error) {
	inspected, err := p.inspectContainer(id)

	return inspected.Labels[Label], err
}

// removeTimeout bounds how long Objects and RemoveObjects each take.
const removeTimeout = time.Minute

// objectKind is a kind of Docker object a namespace creates.
type objectKind struct {
	// list lists the objects of the kind, given a filter.
	list string

	// remove removes one, by its ID.
	remove string

	// ids reads the IDs, or for volumes the names, from what list answers.
	ids func(answer []byte) ([]string, error)
}

// objectKinds are the kinds of Docker objects RemoveObjects removes, in the order it removes them:
// containers with their anonymous volumes, then volumes, then networks.
var objectKinds = []objectKind{
	{list: "/containers/json?all=1&filters=", remove: "/containers/%s?force=1&v=1", ids: objectIDs},
	{list: "/volumes?filters=", remove: "/volumes/%s", ids: volumeNames},
	{list: "/networks?filters=", remove: "/networks/%s", ids: objectIDs},
}

// Objects are the IDs, or for volumes the names, of a namespace's Docker objects of each kind, in
// the order of objectKinds.
type Objects [][]string

// Remove removes the namespace's containers with their anonymous volumes, then its volumes, then
// its networks, as a namespace ends. It logs what it can't list or remove.
func (p *Proxy) Remove() {
	p.RemoveObjects(p.Objects())
}

// Objects lists the namespace's containers, volumes and networks. It logs a kind it can't list,
// and lists none of that kind.
func (p *Proxy) Objects() Objects {
	ctx, cancel := context.WithTimeout(context.Background(), removeTimeout)
	defer cancel()

	objects := make(Objects, len(objectKinds))

	for i, kind := range objectKinds {
		ids, err := p.listIDs(ctx, kind)
		if err != nil {
			slog.Error("list the namespace's Docker objects", "path", kind.list, "err", err)
		}

		objects[i] = ids
	}

	return objects
}

// RemoveObjects removes `objects`, as Objects listed them: containers with their anonymous
// volumes, then volumes, then networks. It logs what it can't remove.
func (p *Proxy) RemoveObjects(objects Objects) {
	ctx, cancel := context.WithTimeout(context.Background(), removeTimeout)
	defer cancel()

	for i, kind := range objectKinds {
		for _, id := range objects[i] {
			path := fmt.Sprintf(kind.remove, url.PathEscape(id))
			if err := p.call(ctx, http.MethodDelete, path, nil, nil); err != nil {
				slog.Error("remove the namespace's Docker object", "path", path, "err", err)
			}
		}
	}
}

// listIDs lists the IDs, or for volumes the names, of the namespace's objects of `kind`.
func (p *Proxy) listIDs(ctx context.Context, kind objectKind) ([]string, error) {
	var answer json.RawMessage
	if err := p.call(ctx, http.MethodGet, kind.list+p.filters(nil), nil, &answer); err != nil {
		return nil, err
	}

	return kind.ids(answer)
}

// objectIDs reads the IDs from a list of containers or networks.
func objectIDs(answer []byte) ([]string, error) {
	var objects []struct{ ID string }
	if err := json.Unmarshal(answer, &objects); err != nil {
		return nil, err
	}

	ids := make([]string, 0, len(objects))
	for _, object := range objects {
		ids = append(ids, object.ID)
	}

	return ids, nil
}

// volumeNames reads the names from a list of volumes.
func volumeNames(answer []byte) ([]string, error) {
	var volumes struct {
		Volumes []struct{ Name string }
	}
	if err := json.Unmarshal(answer, &volumes); err != nil {
		return nil, err
	}

	names := make([]string, 0, len(volumes.Volumes))
	for _, volume := range volumes.Volumes {
		names = append(names, volume.Name)
	}

	return names, nil
}

// tunnel passes an upgraded request (attach, exec, BuildKit's session) through, and once the daemon
// switches protocols, the bytes either way. ReverseProxy's own upgrade handling re-serializes the
// daemon's 101 with a Content-Length of 0, which the Docker CLI reads as an empty body, so attach
// and exec hang. A request the daemon doesn't upgrade gets its response, and nothing more goes to
// the daemon on its connection, so every request is one the proxy has seen.
func (p *Proxy) tunnel(w http.ResponseWriter, r *http.Request) {
	upstream, err := p.dial(r.Context())
	if err != nil {
		refuse(w, http.StatusBadGateway, err)
		return
	}
	defer upstream.Close()

	if err := r.Write(upstream); err != nil {
		refuse(w, http.StatusBadGateway, err)
		return
	}

	reader := bufio.NewReader(upstream)

	response, err := http.ReadResponse(reader, r)
	if err != nil {
		refuse(w, http.StatusBadGateway, err)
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
		refuse(w, http.StatusInternalServerError, errors.New("the connection can't be taken over"))
		return
	}

	client, buffered, err := hijacker.Hijack()
	if err != nil {
		return
	}
	defer client.Close()

	stop := context.AfterFunc(r.Context(), func() {
		_ = client.Close()
		_ = upstream.Close()
	})
	defer stop()

	_, err = fmt.Fprintf(client, "HTTP/%d.%d %s\r\n", response.ProtoMajor, response.ProtoMinor,
		response.Status)
	if err == nil {
		err = response.Header.Write(client)
	}

	if err == nil {
		_, err = io.WriteString(client, "\r\n")
	}

	if err == nil {
		err = writeBuffered(client, reader)
	}

	if err == nil {
		err = writeBuffered(upstream, buffered.Reader)
	}

	if err != nil {
		return
	}

	tcpproxy.Pipe(client, upstream)
}

// writeBuffered writes to `w` what `reader` has buffered and not yet read: what came after the
// end of the request or response it read.
func writeBuffered(w io.Writer, reader *bufio.Reader) error {
	buffered, _ := reader.Peek(reader.Buffered())
	_, err := w.Write(buffered)

	return err
}
