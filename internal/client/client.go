// Package client calls a running namespace's API, and lists the namespaces running.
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
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/gofrs/flock"

	"github.com/orianna-ai/network-namespace/internal/api"
	"github.com/orianna-ai/network-namespace/internal/paths"
	"github.com/orianna-ai/network-namespace/internal/seqpacket"
)

// Timeout is how long a call to a namespace's API can take. Exec has no timeout.
const Timeout = 30 * time.Second

// Client calls a running namespace's API.
type Client struct {
	// dir is the namespace's folder.
	dir string

	// name names the namespace.
	name string

	// http calls the namespace's API socket.
	http *http.Client
}

// New returns a client for the namespace `name` in `dir`.
func New(dir, name string) *Client {
	dir = paths.Dir(dir, name)
	socket := paths.APISocket(dir)

	return &Client{dir: dir, name: name, http: &http.Client{
		Timeout: Timeout,
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				var dialer net.Dialer
				return dialer.DialContext(ctx, "unix", socket)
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

// Delete ends the namespace, and waits until it has.
func (c *Client) Delete() error {
	if err := c.call(http.MethodDelete, "/v1/namespace", nil, nil); err != nil {
		return err
	}

	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(paths.APISocket(c.dir)); errors.Is(err, os.ErrNotExist) {
			return nil
		}

		time.Sleep(20 * time.Millisecond)
	}

	return fmt.Errorf("%s didn't end within 10s", c.name)
}

// StartError is why a command exec was given didn't start.
type StartError struct {
	// Code is what exec exits with: 127 if the command wasn't found, 126 if it couldn't be run,
	// and 125 otherwise.
	Code int

	// Message says why the command didn't start.
	Message string
}

func (e *StartError) Error() string { return e.Message }

// Exec runs `command` in the namespace on the caller's stdin, stdout and stderr, passes on the
// caller's signals, and returns its exit code. If the command doesn't start, the error is a
// [*StartError].
func (c *Client) Exec(command []string) (int, error) {
	if err := paths.CheckSocketLengths(c.dir); err != nil {
		return 0, err
	}

	conn, err := net.DialUnix(
		"unixpacket",
		nil,
		&net.UnixAddr{Name: paths.ExecSocket(c.dir), Net: "unixpacket"},
	)
	if err != nil {
		return 0, notRunning(c.name, err)
	}
	defer conn.Close()

	dir, err := os.Getwd()
	if err != nil {
		return 0, err
	}

	request := api.ExecRequest{Command: command, Env: os.Environ(), Dir: dir}
	if err := seqpacket.SendUnix(conn, request, os.Stdin, os.Stdout, os.Stderr); err != nil {
		return 0, err
	}

	var started api.ExecStatus
	if _, err := seqpacket.ReceiveUnix(conn, &started); err != nil {
		return 0, err
	}

	if started.Error != "" {
		code := 125
		if started.ExitCode != nil {
			code = *started.ExitCode
		}

		return 0, &StartError{Code: code, Message: started.Error}
	}

	signals := make(chan os.Signal, 8)

	signal.Notify(
		signals,
		syscall.SIGINT,
		syscall.SIGTERM,
		syscall.SIGHUP,
		syscall.SIGQUIT,
		syscall.SIGWINCH,
	)
	defer signal.Stop(signals)

	go func() {
		for sig := range signals {
			_ = seqpacket.SendUnix(conn, api.ExecSignal{Signal: int(sig.(syscall.Signal))})
		}
	}()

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

// call sends `body` as JSON with `method` to `path` on the namespace's API, and decodes the reply
// into `result`, or returns the error the API gave.
func (c *Client) call(method, path string, body, result any) error {
	if err := paths.CheckSocketLengths(c.dir); err != nil {
		return err
	}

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

	response, err := c.http.Do(request)
	if err != nil {
		var netErr net.Error
		if errors.As(err, &netErr) && netErr.Timeout() {
			return fmt.Errorf(
				"%s didn't answer within %s; see %s",
				c.name,
				Timeout,
				paths.Log(c.dir),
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
// It writes the namespace's name in its directory, which list reads.
func Lock(dir, name string) (func(), error) {
	lock, err := namespaceLock(dir, name)
	if err != nil {
		return nil, err
	}

	if err := lock.Lock(); err != nil {
		return nil, fmt.Errorf("lock %s: %w", lock.Path(), err)
	}

	if err := os.WriteFile(paths.NameFile(paths.Dir(dir, name)), []byte(name), 0o600); err != nil {
		lock.Close()
		return nil, err
	}

	return func() { lock.Close() }, nil
}

// namespaceLock is the namespace's lock file, in its folder.
func namespaceLock(dir, name string) (*flock.Flock, error) {
	folder := paths.Dir(dir, name)
	if err := os.MkdirAll(folder, 0o700); err != nil {
		return nil, err
	}

	return flock.New(paths.Lock(folder)), nil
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

// List lists the namespaces running in `dir`, by name, and removes the sockets of ones that aren't.
// A namespace that can't be read is listed with the error.
func List(dir string) ([]Listed, error) {
	entries, err := os.ReadDir(dir)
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

		folder := filepath.Join(dir, entry.Name())

		data, err := os.ReadFile(filepath.Join(folder, "name"))
		if err != nil {
			continue
		}

		name := string(data)
		if api.ValidateName(name) != nil || paths.Dir(dir, name) != folder {
			continue
		}

		if _, err := os.Lstat(paths.APISocket(folder)); errors.Is(err, os.ErrNotExist) {
			continue
		}

		wg.Go(func() {
			namespace, err := New(dir, name).Get()
			if errors.Is(err, ErrNotRunning) {
				removeStale(dir, name)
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
func removeStale(dir, name string) {
	lock, err := namespaceLock(dir, name)
	if err != nil {
		return
	}

	locked, err := lock.TryLock()
	defer lock.Close()

	if err != nil || !locked {
		return
	}

	if _, err := New(dir, name).Get(); errors.Is(err, ErrNotRunning) {
		folder := paths.Dir(dir, name)
		_ = os.Remove(paths.APISocket(folder))
		_ = os.Remove(paths.ExecSocket(folder))
	}
}
