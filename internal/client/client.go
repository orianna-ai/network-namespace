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

	"golang.org/x/sys/unix"

	"github.com/orianna-ai/network-namespace/internal/api"
	"github.com/orianna-ai/network-namespace/internal/seqpacket"
)

// Timeout is how long a call to a namespace's API can take. Exec has no timeout.
const Timeout = 30 * time.Second

// Client calls a running namespace's API.
type Client struct {
	// dir is the directory namespaces are in.
	dir string

	// name names the namespace.
	name string

	// http calls the namespace's API socket.
	http *http.Client
}

// New returns a client for the namespace `name` in `dir`.
func New(dir, name string) *Client {
	path := api.SocketPath(dir, name)

	return &Client{dir: dir, name: name, http: &http.Client{
		Timeout: Timeout,
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				var dialer net.Dialer
				return dialer.DialContext(ctx, "unix", path)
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
func (c *Client) Update(spec api.Spec) (api.Namespace, error) {
	var namespace api.Namespace
	return namespace, c.call(http.MethodPut, "/v1/namespace/spec", spec, &namespace)
}

// Add adds `spec`'s routes to the namespace's, as [api.Spec.AddRoute] does, and returns the
// namespace as it is then.
func (c *Client) Add(spec api.Spec) (api.Namespace, error) {
	var namespace api.Namespace
	return namespace, c.call(http.MethodPatch, "/v1/namespace/spec", spec, &namespace)
}

// Delete ends the namespace, and waits until it has.
func (c *Client) Delete() error {
	if err := c.call(http.MethodDelete, "/v1/namespace", nil, nil); err != nil {
		return err
	}

	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(api.SocketPath(c.dir, c.name)); errors.Is(err, os.ErrNotExist) {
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
	if err := api.CheckSocketPaths(c.dir, c.name); err != nil {
		return 0, err
	}

	conn, err := net.DialUnix(
		"unixpacket",
		nil,
		&net.UnixAddr{Name: api.ExecSocketPath(c.dir, c.name), Net: "unixpacket"},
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

func (c *Client) call(method, path string, body, result any) error {
	if err := api.CheckSocketPaths(c.dir, c.name); err != nil {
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
				api.LogPath(c.dir, c.name),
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

func notRunning(name string, err error) error {
	if errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ECONNREFUSED) ||
		errors.Is(err, syscall.ENOENT) {
		return fmt.Errorf("%s: %w", name, ErrNotRunning)
	}

	return err
}

// Lock takes the namespace's lock, waiting for it if it's taken, and returns the function that
// lets it go. configure holds it while it checks whether the namespace is running and starts it.
// The namespace's directory, with its name in it, is made first if it isn't there.
func Lock(dir, name string) (func(), error) {
	return lock(dir, name, unix.LOCK_EX)
}

func lock(dir, name string, how int) (func(), error) {
	if err := os.MkdirAll(api.Dir(dir, name), 0o700); err != nil {
		return nil, err
	}

	if err := os.WriteFile(api.NamePath(dir, name), []byte(name), 0o600); err != nil {
		return nil, err
	}

	file, err := os.OpenFile(api.LockPath(dir, name), os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, err
	}

	for {
		err = unix.Flock(int(file.Fd()), how)
		if !errors.Is(err, unix.EINTR) {
			break
		}
	}

	if err != nil {
		file.Close()
		return nil, fmt.Errorf("lock %s: %w", api.LockPath(dir, name), err)
	}

	return func() { file.Close() }, nil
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

		data, err := os.ReadFile(filepath.Join(dir, entry.Name(), "name"))
		if err != nil {
			continue
		}

		name := string(data)
		if api.ValidateName(name) != nil || api.Dir(dir, name) != filepath.Join(dir, entry.Name()) {
			continue
		}

		if _, err := os.Lstat(api.SocketPath(dir, name)); errors.Is(err, os.ErrNotExist) {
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

// removeStale removes the sockets of a namespace that isn't running, unless configure is starting
// it.
func removeStale(dir, name string) {
	unlock, err := lock(dir, name, unix.LOCK_EX|unix.LOCK_NB)
	if err != nil {
		return
	}
	defer unlock()

	if _, err := New(dir, name).Get(); errors.Is(err, ErrNotRunning) {
		_ = os.Remove(api.SocketPath(dir, name))
		_ = os.Remove(api.ExecSocketPath(dir, name))
	}
}
