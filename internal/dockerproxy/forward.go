//go:build linux

package dockerproxy

import (
	"bufio"
	"encoding/json"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/netip"
	"net/url"
	"path"
	"strconv"
	"strings"
	"time"
)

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

// containerOwner is the name of the namespace that created a container, or "" if none did.
func (p *Proxy) containerOwner(id string) (string, error) {
	inspected, err := p.inspectContainer(id)

	return inspected.Labels[Label], err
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
			if _, err := p.outbound.Add(uint16(n), target, inspected.ID); err != nil {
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

// filters is the Docker API filter for the namespace's containers, with `more` filters.
func (p *Proxy) filters(more map[string][]string) string {
	filters := map[string][]string{"label": {Label + "=" + p.namespace}}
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

	for _, listed := range containers {
		checked[listed.ID] = true
		p.forwardContainer(listed.ID)
	}

	for _, port := range p.outbound.List() {
		if checked[port.Owner] {
			continue
		}

		checked[port.Owner] = true

		if inspected, err := p.inspectContainer(port.Owner); err != nil || !inspected.Running {
			p.outbound.RemoveOwner(port.Owner)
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
			p.outbound.RemoveOwner(event.Actor.ID)
		}
	}
}
