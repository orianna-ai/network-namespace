//go:build linux

// Package client starts namespaces, calls a running namespace's API, and lists the namespaces
// running.
package client

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/orianna-ai/network-namespace/internal/api"
	"github.com/orianna-ai/network-namespace/internal/paths"
	"github.com/orianna-ai/network-namespace/internal/seqpacket"
	"github.com/orianna-ai/network-namespace/internal/unixsocket"
)

// deleteTimeout is how long Delete waits for the namespace to end, which includes removing its
// Docker containers, volumes and networks.
const deleteTimeout = 90 * time.Second

// callTimeout is how long a call to a namespace's API can take. Exec has no timeout.
const callTimeout = 30 * time.Second

// Client calls a running namespace's API.
type Client struct {
	// dir is the namespace's folder.
	dir paths.NamespaceDir

	// name names the namespace.
	name string

	// httpClient calls the namespace's API socket.
	httpClient *http.Client
}

// New returns a client for the namespace `name` in `root`.
func New(root paths.RootDir, name string) *Client {
	dir := root.Namespace(name)
	socket := dir.APISocket()

	return &Client{dir: dir, name: name, httpClient: &http.Client{
		Timeout: callTimeout,
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return unixsocket.Dial(ctx, "unix", socket)
			},
		},
	}}
}

// Get describes the namespace.
func (c *Client) Get(ctx context.Context) (api.Namespace, error) {
	var namespace api.Namespace
	return namespace, c.call(ctx, http.MethodGet, "/v1/namespace", nil, &namespace)
}

// pollInterval is how often WaitListening asks the namespace which ports listen inside.
const pollInterval = 100 * time.Millisecond

// WaitListening waits until each of `ports` listens inside the namespace, as
// [api.NamespaceStatus.ListeningPorts] shows, asking every pollInterval. It returns an error if
// `ctx` ends first, naming the ports not yet listening and the context's cause, or if the namespace
// isn't running or ends meanwhile.
func (c *Client) WaitListening(ctx context.Context, ports []uint16) error {
	ticker := time.NewTicker(pollInterval)
	defer ticker.Stop()

	waiting := ports

	for asked := false; ; asked = true {
		namespace, err := c.Get(ctx)
		if err != nil {
			return c.waitError(ctx, err, asked, waiting)
		}

		if waiting = notListening(ports, namespace); len(waiting) == 0 {
			return nil
		}

		select {
		case <-ctx.Done():
			return c.waitError(ctx, ctx.Err(), asked, waiting)
		case <-ticker.C:
		}
	}
}

// waitError is why WaitListening stopped waiting for `waiting` with `err`: `ctx` ended, the
// namespace ended after it was `asked` once, or the error Get gave.
func (c *Client) waitError(ctx context.Context, err error, asked bool, waiting []uint16) error {
	switch {
	case ctx.Err() != nil:
		return fmt.Errorf("%s isn't listening on TCP %s: %w", c.name, portList(waiting),
			context.Cause(ctx))
	case asked && errors.Is(err, ErrNotRunning):
		return fmt.Errorf("%s ended while waiting for TCP %s: %w", c.name, portList(waiting),
			ErrNotRunning)
	default:
		return err
	}
}

// notListening are the ports of `ports` that aren't in `namespace`'s listening ports.
func notListening(ports []uint16, namespace api.Namespace) []uint16 {
	var listening []uint16
	if namespace.Status != nil {
		listening = namespace.Status.ListeningPorts
	}

	return slices.DeleteFunc(slices.Clone(ports), func(port uint16) bool {
		return slices.Contains(listening, port)
	})
}

// portList is `ports` as a list for a message, as "port 3000" or "ports 3000, 8080".
func portList(ports []uint16) string {
	words := make([]string, len(ports))
	for i, port := range ports {
		words[i] = strconv.Itoa(int(port))
	}

	if len(words) == 1 {
		return "port " + words[0]
	}

	return "ports " + strings.Join(words, ", ")
}

// AddRoutes adds `spec`'s routes to the namespace's, each in place of the route of its name, as
// [api.NamespaceSpec.AddRoute] does, and returns the namespace as it is then.
func (c *Client) AddRoutes(ctx context.Context, spec api.NamespaceSpec) (api.Namespace, error) {
	var namespace api.Namespace
	return namespace, c.call(ctx, http.MethodPatch, "/v1/namespace", spec, &namespace)
}

// RemoveRoutes removes the routes named `names`, and returns the namespace as it is then. It's an
// error, which changes nothing, if the namespace has no route of one of the names.
func (c *Client) RemoveRoutes(ctx context.Context, names []string) (api.Namespace, error) {
	var namespace api.Namespace

	request := api.RemoveRoutesRequest{Names: names}

	return namespace, c.call(ctx, http.MethodDelete, "/v1/namespace/routes", request, &namespace)
}

// Delete ends the namespace and removes its folder, unless a create has started it again meanwhile.
func (c *Client) Delete(ctx context.Context) error {
	if err := c.end(ctx); err != nil {
		return err
	}

	return removeDir(c.dir)
}

// end ends the namespace, and waits until it has: until the API socket it called is gone. A create
// of the same name can start a new namespace meanwhile, with a new socket at the same path, which
// doesn't count. It leaves the namespace's folder.
func (c *Client) end(ctx context.Context) error {
	path := c.dir.APISocket()

	socket, err := os.Stat(path)
	if err != nil {
		return notRunning(c.name, err)
	}

	if err := c.call(ctx, http.MethodDelete, "/v1/namespace", nil, nil); err != nil {
		return err
	}

	deadline := time.Now().Add(deleteTimeout)
	for time.Now().Before(deadline) {
		if !unixsocket.IsSame(path, socket) {
			return nil
		}

		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(20 * time.Millisecond):
		}
	}

	return fmt.Errorf("%s didn't end within %s", c.name, deleteTimeout)
}

// removeDir removes the namespace's folder, with its log and lock, once the namespace has ended,
// unless a create has started it again meanwhile. It holds the namespace's lock, so no create
// starts it while it does.
func removeDir(dir paths.NamespaceDir) error {
	unlock, err := lock(dir)
	if err != nil {
		return err
	}
	defer unlock()

	if _, err := os.Lstat(dir.APISocket()); err == nil {
		return nil
	}

	return os.RemoveAll(string(dir))
}

// call sends `body` as JSON with `method` to `path` on the namespace's API, and decodes the reply
// into `result`, or returns the error the API gave.
func (c *Client) call(ctx context.Context, method, path string, body, result any) error {
	var data []byte

	if body != nil {
		var err error
		if data, err = json.Marshal(body); err != nil {
			return err
		}
	}

	request, err := http.NewRequestWithContext(
		ctx,
		method,
		"http://network-namespace"+path,
		bytes.NewReader(data),
	)
	if err != nil {
		return err
	}

	response, err := c.httpClient.Do(request)
	if err != nil {
		if netErr, ok := errors.AsType[net.Error](err); ok && netErr.Timeout() {
			return fmt.Errorf(
				"%s didn't answer within %s; see %s",
				c.name,
				callTimeout,
				c.dir.LogFile(),
			)
		}

		return notRunning(c.name, err)
	}
	defer response.Body.Close()

	err = decodeReply(response, result)
	if other := response.Header.Get(api.VersionHeader); err != nil && other != api.Version() {
		return fmt.Errorf(
			"namespace %s runs network-namespace %s, not %s; delete and create it again: %w",
			c.name,
			cmp.Or(other, "of another version"),
			api.Version(),
			err,
		)
	}

	return err
}

// decodeReply decodes the API's reply into `result`, or returns the error the API gave.
func decodeReply(response *http.Response, result any) error {
	if response.StatusCode != http.StatusOK {
		var failure struct {
			Error string `json:"error"`
		}

		_ = json.NewDecoder(response.Body).Decode(&failure)
		if failure.Error == "" {
			failure.Error = response.Status
		}

		return errors.New(failure.Error)
	}

	if result == nil {
		return nil
	}

	return json.NewDecoder(response.Body).Decode(result)
}

// ErrNotRunning is the error a call returns, wrapped, when no namespace of the name is running.
var ErrNotRunning = errors.New("no namespace of that name is running")

// notRunning wraps ErrNotRunning for a dial error that means nothing serves the namespace.
func notRunning(name string, err error) error {
	if errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ECONNREFUSED) ||
		errors.Is(err, syscall.ENOENT) {
		return fmt.Errorf("%s: %w", name, ErrNotRunning)
	}

	return err
}

// Exec runs `command` in the namespace on the caller's stdin, stdout and stderr, passes on the
// caller's signals, and returns its exit code. If the command doesn't start, the error is a
// [*StartError].
func (c *Client) Exec(ctx context.Context, command []string) (int, error) {
	socket := c.dir.ExecSocket()

	conn, err := unixsocket.Dial(ctx, "unixpacket", socket)
	if err != nil {
		return 0, notRunning(c.name, err)
	}
	defer conn.Close()

	if err := startCommand(conn, command); err != nil {
		return 0, err
	}

	stop := forwardSignals(conn)
	defer stop()

	for {
		var message api.ExecStatus
		if _, err := seqpacket.ReceiveUnix(conn, &message); err != nil {
			return 0, fmt.Errorf("lost %s before the command exited: %w", c.name, err)
		}

		if message.ExitCode != nil {
			return *message.ExitCode, nil
		}
	}
}
