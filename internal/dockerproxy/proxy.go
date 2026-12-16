//go:build linux

// Package dockerproxy gives a namespace its own view of a shared Docker daemon. It serves the
// Docker API inside the namespace and passes requests through, except that:
//
//   - Containers, volumes and networks it creates are labelled with the namespace's name, as are
//     the volumes a container's binds and mounts create.
//   - Ports containers publish on the host's wildcard or loopback addresses are published on the
//     namespace's own address instead, and forwarded to the same port on localhost inside. Two
//     namespaces can then both publish the same ports.
//   - It refuses requests that would publish ports anywhere else: another address, a swarm
//     service, or a container or build on the host's network or on the network of a container
//     another namespace created.
//
// Remove removes everything labelled with the namespace's name, as the namespace ends or its route
// to Docker goes.
package dockerproxy

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"net/http/httputil"
	"net/netip"
	"net/url"
	"path"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/orianna-ai/network-namespace/internal/api"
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
	reverse.ModifyResponse = p.afterStart
	reverse.ErrorHandler = func(w http.ResponseWriter, r *http.Request, err error) {
		slog.Warn("pass a request to Docker", "path", r.URL.Path, "err", err)
		refuse(w, http.StatusBadGateway, err)
	}

	p.server = &http.Server{
		Handler:     p.handler(reverse),
		BaseContext: func(net.Listener) context.Context { return p.ctx },
		ErrorLog:    slog.NewLogLogger(slog.Default().Handler(), slog.LevelError),
	}

	p.watching.Go(p.watchEvents)

	go func() {
		if err := p.server.Serve(listener); !errors.Is(err, http.ErrServerClosed) {
			slog.Error("serve the Docker API", "err", err)
		}
	}()
}

// handler serves the Docker API through `reverse`: it refuses swarm, rewrites container creates
// and checks builds before they pass, and tunnels upgraded connections.
func (p *Proxy) handler(reverse *httputil.ReverseProxy) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		clean := path.Clean(r.URL.Path)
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

// daemonHost is the host in the URLs of requests to the Docker daemon, which its transport
// ignores.
const daemonHost = "docker"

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
