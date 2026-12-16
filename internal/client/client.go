// Package client starts namespaces, calls a running namespace's API, and lists the namespaces
// running.
package client

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/signal"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/gofrs/flock"

	"github.com/orianna-ai/network-namespace/internal/api"
	"github.com/orianna-ai/network-namespace/internal/paths"
	"github.com/orianna-ai/network-namespace/internal/seqpacket"
	"github.com/orianna-ai/network-namespace/internal/unixsocket"
)

// DeleteTimeout is how long Delete waits for the namespace to end, which includes removing its
// Docker containers, volumes and networks.
const DeleteTimeout = 90 * time.Second

// Timeout is how long a call to a namespace's API can take. Exec has no timeout.
const Timeout = 30 * time.Second

// Client calls a running namespace's API.
type Client struct {
	// root is the folder that holds every namespace.
	root string

	// name names the namespace.
	name string

	// httpClient calls the namespace's API socket.
	httpClient *http.Client
}

// New returns a client for the namespace `name` in `root`.
func New(root, name string) *Client {
	socket := paths.APISocket(root, name)

	return &Client{root: root, name: name, httpClient: &http.Client{
		Timeout: Timeout,
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return unixsocket.Dial(ctx, "unix", socket)
			},
		},
	}}
}

// Get describes the namespace.
func (c *Client) Get() (api.Namespace, error) {
	var namespace api.Namespace
	return namespace, c.call(http.MethodGet, "/v1/namespace", nil, &namespace)
}

// Update replaces the namespace's routes with `spec`'s, and returns the namespace as it is then.
func (c *Client) Update(spec api.NamespaceSpec) (api.Namespace, error) {
	var namespace api.Namespace
	return namespace, c.call(http.MethodPut, "/v1/namespace", spec, &namespace)
}

// Add adds `spec`'s routes to the namespace's, as [api.NamespaceSpec.AddRoute] does, and returns
// the namespace as it is then.
func (c *Client) Add(spec api.NamespaceSpec) (api.Namespace, error) {
	var namespace api.Namespace
	return namespace, c.call(http.MethodPatch, "/v1/namespace", spec, &namespace)
}

// RemoveRoutes removes the routes that match `filter`, as [api.Route.Matches] has it, and returns
// the namespace as it is then. It's an error if none does.
func (c *Client) RemoveRoutes(filter api.Route) (api.Namespace, error) {
	var namespace api.Namespace
	return namespace, c.call(http.MethodDelete, "/v1/namespace/routes", filter, &namespace)
}

// Delete ends the namespace, and waits until it has: until the API socket it called is gone.
// A create of the same name can start a new namespace meanwhile, with a new socket at the same
// path, which doesn't count.
func (c *Client) Delete() error {
	path := paths.APISocket(c.root, c.name)

	socket, err := os.Stat(path)
	if err != nil {
		return notRunning(c.name, err)
	}

	if err := c.call(http.MethodDelete, "/v1/namespace", nil, nil); err != nil {
		return err
	}

	deadline := time.Now().Add(DeleteTimeout)
	for time.Now().Before(deadline) {
		if !sameSocket(path, socket) {
			return nil
		}

		time.Sleep(20 * time.Millisecond)
	}

	return fmt.Errorf("%s didn't end within %s", c.name, DeleteTimeout)
}

// sameSocket reports whether the file at `path` is still `socket`. A new socket can reuse the old
// one's inode once it's removed, so its modification time must match too.
func sameSocket(path string, socket os.FileInfo) bool {
	current, err := os.Stat(path)

	return err == nil && os.SameFile(current, socket) && current.ModTime().Equal(socket.ModTime())
}

// StartError is why a command exec was given didn't start.
type StartError struct {
	// Code is what exec exits with: 127 if the command wasn't found, 126 if it couldn't be run,
	// and 125 otherwise.
	Code int

	// Message says why the command didn't start.
	Message string
}

// Error says why the command didn't start.
func (e *StartError) Error() string { return e.Message }

// Exec runs `command` in the namespace on the caller's stdin, stdout and stderr, passes on the
// caller's signals, and returns its exit code. If the command doesn't start, the error is a
// [*StartError].
func (c *Client) Exec(command []string) (int, error) {
	socket := paths.ExecSocket(c.root, c.name)

	conn, err := unixsocket.Dial(context.Background(), "unixpacket", socket)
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

// startCommand asks the daemon over `conn` to start `command` on this process's stdin, stdout,
// stderr, working directory and environment, and waits until it has. If the command didn't start,
// the error is a [*StartError].
func startCommand(conn *net.UnixConn, command []string) error {
	dir, err := os.Getwd()
	if err != nil {
		return err
	}

	request := api.ExecRequest{Command: command, Env: os.Environ(), Dir: dir}
	if err := seqpacket.SendUnix(conn, request, os.Stdin, os.Stdout, os.Stderr); err != nil {
		return err
	}

	var started api.ExecStatus
	if _, err := seqpacket.ReceiveUnix(conn, &started); err != nil {
		return err
	}

	if started.Error == "" {
		return nil
	}

	code := api.ExitFailure
	if started.ExitCode != nil {
		code = *started.ExitCode
	}

	return &StartError{Code: code, Message: started.Error}
}

// forwardSignals passes the signals exec passes on to the command over `conn` until the returned
// function is called.
func forwardSignals(conn *net.UnixConn) func() {
	signals := make(chan os.Signal, 8)

	signal.Notify(
		signals,
		syscall.SIGINT,
		syscall.SIGTERM,
		syscall.SIGHUP,
		syscall.SIGQUIT,
		syscall.SIGCONT,
		syscall.SIGWINCH,
	)

	go func() {
		for sig := range signals {
			_ = seqpacket.SendUnix(conn, api.ExecSignal{Signal: int(sig.(syscall.Signal))})
		}
	}()

	return func() {
		signal.Stop(signals)
		close(signals)
	}
}

// call sends `body` as JSON with `method` to `path` on the namespace's API, and decodes the reply
// into `result`, or returns the error the API gave.
func (c *Client) call(method, path string, body, result any) error {
	var data []byte

	if body != nil {
		var err error
		if data, err = json.Marshal(body); err != nil {
			return err
		}
	}

	request, err := http.NewRequest(method, "http://network-namespace"+path, bytes.NewReader(data))
	if err != nil {
		return err
	}

	response, err := c.httpClient.Do(request)
	if err != nil {
		if netErr, ok := errors.AsType[net.Error](err); ok && netErr.Timeout() {
			return fmt.Errorf(
				"%s didn't answer within %s; see %s",
				c.name,
				Timeout,
				paths.Log(c.root, c.name),
			)
		}

		return notRunning(c.name, err)
	}
	defer response.Body.Close()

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

// ErrNotRunning is returned when no namespace of the name is running.
var ErrNotRunning = errors.New("no namespace of that name is running")

// notRunning returns ErrNotRunning for a dial error that means nothing serves the namespace.
func notRunning(name string, err error) error {
	if errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ECONNREFUSED) ||
		errors.Is(err, syscall.ENOENT) {
		return fmt.Errorf("%s: %w", name, ErrNotRunning)
	}

	return err
}

// Lock takes the namespace's lock, waiting for it if it's taken, and returns the function that
// lets it go. create holds it while it checks whether the namespace is running and starts it.
func Lock(root, name string) (func(), error) {
	lock, err := namespaceLock(root, name)
	if err != nil {
		return nil, err
	}

	if err := lock.Lock(); err != nil {
		return nil, fmt.Errorf("lock %s: %w", lock.Path(), err)
	}

	return func() { lock.Close() }, nil
}

// namespaceLock is the namespace's lock file, in its folder.
func namespaceLock(root, name string) (*flock.Flock, error) {
	if err := os.MkdirAll(paths.NamespaceDir(root, name), 0o700); err != nil {
		return nil, err
	}

	return flock.New(paths.NamespaceLock(root, name)), nil
}

// Listed is a namespace List found: the namespace, or why it couldn't be read.
type Listed struct {
	// Name names the namespace.
	Name string

	// Namespace is the namespace, if Err is nil.
	Namespace api.Namespace

	// Err is why the namespace couldn't be read.
	Err error
}

// MarshalJSON is the namespace as get prints it, or its name and why it couldn't be read.
func (l Listed) MarshalJSON() ([]byte, error) {
	if l.Err == nil {
		return json.Marshal(l.Namespace)
	}

	return json.Marshal(struct {
		Name  string `json:"name"`
		Error string `json:"error"`
	}{l.Name, l.Err.Error()})
}

// List lists the namespaces running in `root`, by name, and removes the sockets of ones that
// aren't. A namespace that can't be read is listed with the error.
func List(root string) ([]Listed, error) {
	entries, err := os.ReadDir(paths.Namespaces(root))
	if errors.Is(err, os.ErrNotExist) {
		return []Listed{}, nil
	}

	if err != nil {
		return nil, err
	}

	var (
		mu     sync.Mutex
		wg     sync.WaitGroup
		listed = []Listed{}
	)

	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}

		name := entry.Name()
		if api.ValidateName(name) != nil {
			continue
		}

		if _, err := os.Lstat(paths.APISocket(root, name)); errors.Is(err, os.ErrNotExist) {
			continue
		}

		wg.Go(func() {
			namespace, err := New(root, name).Get()
			if errors.Is(err, ErrNotRunning) {
				removeStale(root, name)
				return
			}

			mu.Lock()

			listed = append(listed, Listed{Name: name, Namespace: namespace, Err: err})
			mu.Unlock()
		})
	}

	wg.Wait()

	slices.SortFunc(listed, func(a, b Listed) int { return strings.Compare(a.Name, b.Name) })

	return listed, nil
}

// removeStale removes the sockets of a namespace that isn't running, unless create is starting
// it.
func removeStale(root, name string) {
	lock, err := namespaceLock(root, name)
	if err != nil {
		return
	}

	locked, err := lock.TryLock()
	defer lock.Close()

	if err != nil || !locked {
		return
	}

	if _, err := New(root, name).Get(); errors.Is(err, ErrNotRunning) {
		_ = os.Remove(paths.APISocket(root, name))
		_ = os.Remove(paths.ExecSocket(root, name))
	}
}
