//go:build linux

package dockerproxy

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
)

// rewriteCreate rewrites the body of the container create request `r` with rewriteBody, and
// creates the named volumes its binds mount, labelled.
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

	hostRaw := member(create, "HostConfig")

	host := map[string]json.RawMessage{}
	if hostRaw != nil {
		if host, err = decodeObject(hostRaw); err != nil {
			return nil, fmt.Errorf("HostConfig: %w", err)
		}
	}

	if err := p.checkNetworkMode(host); err != nil {
		return nil, err
	}

	bindingsRaw := member(host, "PortBindings")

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
		if host["PortBindings"], err = json.Marshal(bindings); err != nil {
			return nil, err
		}
	}

	if err := p.labelMounts(host); err != nil {
		return nil, err
	}

	if hostRaw != nil || len(bindings) > 0 {
		if create["HostConfig"], err = json.Marshal(host); err != nil {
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
	raw := member(host, "Mounts")
	if raw == nil {
		return nil
	}

	var mounts []map[string]json.RawMessage
	if err := json.Unmarshal(raw, &mounts); err != nil {
		return fmt.Errorf("mounts: %w", err)
	}

	for _, mount := range mounts {
		var kind string
		if raw := member(mount, "Type"); raw != nil {
			_ = json.Unmarshal(raw, &kind)
		}

		if kind != "volume" {
			continue
		}

		optionsRaw := member(mount, "VolumeOptions")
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
		if mount["VolumeOptions"], err = json.Marshal(options); err != nil {
			return err
		}
	}

	var err error

	host["Mounts"], err = json.Marshal(mounts)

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
	raw := member(host, "NetworkMode")
	if raw == nil {
		return nil
	}

	var mode string
	if err := json.Unmarshal(raw, &mode); err != nil {
		return fmt.Errorf("NetworkMode: %w", err)
	}

	return p.checkNetwork(mode)
}

// publishAll binds the ports -P publishes, the image's and the request's exposed ports, to
// the wildcard address, and turns -P off, so the daemon publishes no ports the proxy hasn't seen.
func (p *Proxy) publishAll(
	create, host map[string]json.RawMessage,
	bindings map[string][]*binding,
) error {
	raw := member(host, "PublishAllPorts")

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
	if raw := member(create, "Image"); raw != nil {
		_ = json.Unmarshal(raw, &image)
	}

	var exposed map[string]json.RawMessage
	if raw := member(create, "ExposedPorts"); raw != nil {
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

// label labels the container with the namespace's name.
func (p *Proxy) label(create map[string]json.RawMessage) error {
	raw := member(create, "Labels")

	labels := map[string]string{}
	if raw != nil {
		if err := json.Unmarshal(raw, &labels); err != nil {
			return fmt.Errorf("labels: %w", err)
		}
	}

	if labels == nil {
		labels = map[string]string{}
	}

	labels[Label] = p.namespace

	var err error

	create["Labels"], err = json.Marshal(labels)

	return err
}

// decodeBindings decodes HostConfig.PortBindings, which is null if `raw` is nil.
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

			var b binding
			if err := json.Unmarshal(raw, &b); err != nil {
				return nil, fmt.Errorf("port %s: %w", port, err)
			}

			bindings[port] = append(bindings[port], &b)
		}
	}

	return bindings, nil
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
