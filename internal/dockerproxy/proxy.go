// Package dockerproxy gives a namespace its own view of a shared Docker daemon. It serves the
// Docker API inside the namespace and passes every request through, except that ports a container
// publishes on the host's wildcard or loopback addresses are published on the namespace's own
// address instead, and forwarded to the same port on localhost inside the namespace. Two
// namespaces can then both publish the same ports.
package dockerproxy

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httputil"
	"net/netip"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/orianna-ai/network-namespace/internal/tcpproxy"
)

var (
	createPath = regexp.MustCompile(`^(/v[0-9.]+)?/containers/create$`)
	startPath  = regexp.MustCompile(`^(/v[0-9.]+)?/containers/([^/]+)/start$`)
)

// Outbound carry ports inside the namespace to the host.
type Outbound interface {
	Add(port uint16, target netip.AddrPort, owner string) (tcpproxy.OutboundPort, error)
	RemoveOwner(owner string)
	Close()
}

// Proxy is a Docker API proxy for one namespace.
type Proxy struct {
	// Address is the namespace's own address on the host, where its containers publish ports.
	Address netip.Addr

	// Upstream is the Docker daemon, as host:port.
	Upstream string

	Outbound Outbound

	listener net.Listener
	ctx      context.Context
	cancel   context.CancelFunc
}

// Start serves the Docker API on `listener` until the proxy is closed.
func (p *Proxy) Start(listener net.Listener) {
	p.listener = listener
	p.ctx, p.cancel = context.WithCancel(context.Background())

	reverse := httputil.NewSingleHostReverseProxy(&url.URL{Scheme: "http", Host: p.Upstream})
	reverse.FlushInterval = -1
	reverse.ModifyResponse = p.afterStart

	go p.watchEvents()
	go func() {
		if err := http.Serve(listener, p.handler(reverse)); err != nil && p.ctx.Err() == nil {
			slog.Error("serve the Docker API", "err", err)
		}
	}()
}

func (p *Proxy) handler(reverse *httputil.ReverseProxy) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && createPath.MatchString(r.URL.Path) {
			if err := p.rewriteCreate(r); err != nil {
				http.Error(
					w,
					fmt.Sprintf(`{"message":"dockerproxy: %s"}`, err),
					http.StatusBadRequest,
				)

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

// tunnel passes an upgraded request (attach, exec, BuildKit's session) through as raw bytes.
// ReverseProxy's own upgrade handling re-serializes the daemon's 101 with a Content-Length of 0,
// which the Docker CLI reads as an empty body, so attach and exec hang.
func (p *Proxy) tunnel(w http.ResponseWriter, r *http.Request) {
	upstream, err := net.Dial("tcp", p.Upstream)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	defer upstream.Close()

	if err := r.Write(upstream); err != nil {
		return
	}

	client, buffered, err := w.(http.Hijacker).Hijack()
	if err != nil {
		return
	}
	defer client.Close()

	pipe(client, upstream, buffered.Reader)
}

func (p *Proxy) rewriteCreate(r *http.Request) error {
	body, err := io.ReadAll(r.Body)
	r.Body.Close()

	if err != nil {
		return err
	}

	body, err = rewritePortBindings(body, p.Address.String(), p.imagePorts)
	if err != nil {
		return err
	}

	r.Body = io.NopCloser(bytes.NewReader(body))
	r.ContentLength = int64(len(body))
	r.Header.Set("Content-Length", strconv.Itoa(len(body)))
	r.TransferEncoding = nil

	return nil
}

// rewritePortBindings publishes every port bound to a wildcard or loopback address on address
// instead, including the ports -P would publish, and leaves the rest of the body untouched.
func rewritePortBindings(
	body []byte,
	address string,
	imagePorts func(image string) []string,
) ([]byte, error) {
	var create map[string]json.RawMessage
	if err := json.Unmarshal(body, &create); err != nil {
		return nil, err
	}

	host := map[string]json.RawMessage{}
	if raw, ok := create["HostConfig"]; ok && string(raw) != "null" {
		if err := json.Unmarshal(raw, &host); err != nil {
			return nil, err
		}
	}

	var networkMode string

	_ = json.Unmarshal(host["NetworkMode"], &networkMode)
	if networkMode == "host" || strings.HasPrefix(networkMode, "container:") {
		return body, nil
	}

	bindings := map[string][]struct{ HostIp, HostPort string }{}
	if raw, ok := host["PortBindings"]; ok && string(raw) != "null" {
		if err := json.Unmarshal(raw, &bindings); err != nil {
			return nil, err
		}
	}

	var publishAll bool

	_ = json.Unmarshal(host["PublishAllPorts"], &publishAll)
	if publishAll {
		var config struct {
			Image        string
			ExposedPorts map[string]json.RawMessage
		}

		_ = json.Unmarshal(body, &config)

		exposed := imagePorts(config.Image)
		for port := range config.ExposedPorts {
			exposed = append(exposed, port)
		}

		for _, port := range exposed {
			if _, ok := bindings[port]; !ok {
				bindings[port] = []struct{ HostIp, HostPort string }{{}}
			}
		}
	}

	rewritten := false

	for _, ports := range bindings {
		for i := range ports {
			switch ports[i].HostIp {
			case "", "0.0.0.0", "127.0.0.1", "::", "::1":
				ports[i].HostIp = address
				rewritten = true
			}
		}
	}

	if !rewritten {
		return body, nil
	}

	var err error
	if host["PortBindings"], err = json.Marshal(bindings); err != nil {
		return nil, err
	}

	if create["HostConfig"], err = json.Marshal(host); err != nil {
		return nil, err
	}

	return json.Marshal(create)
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

// afterStart forwards a container's ports before its start returns, so a boot can connect to
// them as soon as docker run or compose up does.
func (p *Proxy) afterStart(response *http.Response) error {
	match := startPath.FindStringSubmatch(response.Request.URL.Path)
	if match != nil && response.Request.Method == http.MethodPost && response.StatusCode/100 == 2 {
		p.forwardContainer(match[2])
	}

	return nil
}

func (p *Proxy) forwardContainer(id string) {
	var inspect struct {
		ID              string `json:"Id"`
		NetworkSettings struct {
			Ports map[string][]struct{ HostIp, HostPort string }
		}
	}
	if err := p.get("/containers/"+url.PathEscape(id)+"/json", &inspect); err != nil {
		slog.Warn("inspect container", "container", id, "err", err)
		return
	}

	for port, bindings := range inspect.NetworkSettings.Ports {
		if !strings.HasSuffix(port, "/tcp") {
			continue
		}

		for _, binding := range bindings {
			n, err := strconv.ParseUint(binding.HostPort, 10, 16)
			if err == nil && binding.HostIp == p.Address.String() {
				target := netip.AddrPortFrom(p.Address, uint16(n))
				if _, err := p.Outbound.Add(uint16(n), target, inspect.ID); err != nil {
					slog.Warn("forward port", "port", n, "err", err)
				}
			}
		}
	}
}

// watchEvents keeps forwards in step with containers the boot didn't start through this proxy's
// start call (a restart policy, docker restart) and closes them when their container stops.
func (p *Proxy) watchEvents() {
	filters := url.QueryEscape(`{"type":["container"],"event":["start","die","destroy"]}`)
	for p.ctx.Err() == nil {
		request, _ := http.NewRequestWithContext(
			p.ctx,
			http.MethodGet,
			"http://"+p.Upstream+"/events?filters="+filters,
			nil,
		)

		response, err := http.DefaultClient.Do(request)
		if err == nil {
			scanner := bufio.NewScanner(response.Body)
			for scanner.Scan() {
				var event struct {
					Action string
					Actor  struct{ ID string }
				}
				if json.Unmarshal(scanner.Bytes(), &event) != nil {
					continue
				}

				if p.ctx.Err() != nil {
					break
				}

				if event.Action == "start" {
					p.forwardContainer(event.Actor.ID)
				} else {
					p.Outbound.RemoveOwner(event.Actor.ID)
				}
			}

			response.Body.Close()
		}

		time.Sleep(time.Second)
	}
}

// Close stops serving. The ports it forwarded stay open until whoever owns Outbound closes them.
func (p *Proxy) Close() {
	p.cancel()
	_ = p.listener.Close()
}

// upstreamClient makes the proxy's own calls to the Docker daemon, so one that hangs can't hold up
// a container's start forever.
var upstreamClient = &http.Client{Timeout: 30 * time.Second}

func (p *Proxy) get(path string, v any) error {
	response, err := upstreamClient.Get("http://" + p.Upstream + path)
	if err != nil {
		return err
	}
	defer response.Body.Close()

	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("%s", response.Status)
	}

	return json.NewDecoder(response.Body).Decode(v)
}

// pipe copies between client and upstream, sending what client already buffered first.
func pipe(client, upstream net.Conn, buffered *bufio.Reader) {
	done := make(chan struct{}, 2)

	go func() {
		if buffered != nil && buffered.Buffered() > 0 {
			_, _ = io.CopyN(upstream, buffered, int64(buffered.Buffered()))
		}

		_, _ = io.Copy(upstream, client)
		closeWrite(upstream)

		done <- struct{}{}
	}()
	go func() {
		_, _ = io.Copy(client, upstream)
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
