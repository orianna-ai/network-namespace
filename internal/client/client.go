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
	"syscall"
	"time"

	"github.com/orianna-ai/network-namespace/internal/api"
	"github.com/orianna-ai/network-namespace/internal/seqpacket"
)

// Client calls a running namespace's API.
type Client struct {
	name string
	http *http.Client
}

// New returns a client for the namespace `name`.
func New(name string) *Client {
	path := api.SocketPath(name)

	return &Client{name: name, http: &http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var dialer net.Dialer
			return dialer.DialContext(ctx, "unix", path)
		},
	}}}
}

// Get describes the namespace.
func (c *Client) Get() (api.Namespace, error) {
	var namespace api.Namespace
	return namespace, c.call(http.MethodGet, "/v1/namespace", nil, &namespace)
}

// Update changes the namespace's spec, and returns the namespace as it is then.
func (c *Client) Update(spec api.Spec) (api.Namespace, error) {
	var namespace api.Namespace
	return namespace, c.call(http.MethodPut, "/v1/namespace/spec", spec, &namespace)
}

// Delete ends the namespace, and waits until it has.
func (c *Client) Delete() error {
	if err := c.call(http.MethodDelete, "/v1/namespace", nil, nil); err != nil {
		return err
	}

	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(api.SocketPath(c.name)); errors.Is(err, os.ErrNotExist) {
			return nil
		}
		time.Sleep(20 * time.Millisecond)
	}

	return fmt.Errorf("%s didn't end within 10s", c.name)
}

// Exec runs `command` in the namespace on the caller's stdin, stdout and stderr, passes on the
// caller's signals, and returns its exit code.
func (c *Client) Exec(command []string) (int, error) {
	if err := api.CheckDir(); err != nil {
		return 0, err
	}

	conn, err := net.DialUnix("unixpacket", nil, &net.UnixAddr{Name: api.ExecSocketPath(c.name), Net: "unixpacket"})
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

	var started api.ExecMessage
	if _, err := seqpacket.ReceiveUnix(conn, &started); err != nil {
		return 0, err
	}
	if started.Error != "" {
		return 0, errors.New(started.Error)
	}

	signals := make(chan os.Signal, 8)
	signal.Notify(signals, syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP, syscall.SIGQUIT, syscall.SIGWINCH)
	defer signal.Stop(signals)

	go func() {
		for sig := range signals {
			_ = seqpacket.SendUnix(conn, api.ExecMessage{Signal: int(sig.(syscall.Signal))})
		}
	}()

	for {
		var message api.ExecMessage
		if _, err := seqpacket.ReceiveUnix(conn, &message); err != nil {
			return 0, fmt.Errorf("lost %s before the command exited: %w", c.name, err)
		}
		if message.ExitCode != nil {
			return *message.ExitCode, nil
		}
	}
}

func (c *Client) call(method, path string, body, result any) error {
	if err := api.CheckDir(); err != nil {
		return err
	}

	var reader *bytes.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return err
		}
		reader = bytes.NewReader(data)
	} else {
		reader = bytes.NewReader(nil)
	}

	request, err := http.NewRequest(method, "http://network-namespace"+path, reader)
	if err != nil {
		return err
	}
	response, err := c.http.Do(request)
	if err != nil {
		return notRunning(c.name, err)
	}
	defer response.Body.Close()

	if response.StatusCode != http.StatusOK {
		var failure struct{ Error string }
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
	if errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ECONNREFUSED) || errors.Is(err, syscall.ENOENT) {
		return fmt.Errorf("%s: %w", name, ErrNotRunning)
	}
	return err
}

// List lists the namespaces running, by name, and removes what's left of ones that aren't.
func List() ([]api.Namespace, error) {
	if err := api.CheckDir(); err != nil {
		return nil, err
	}

	paths, err := filepath.Glob(filepath.Join(api.Dir(), "*.sock"))
	if err != nil {
		return nil, err
	}

	namespaces := []api.Namespace{}

	for _, path := range paths {
		name := strings.TrimSuffix(filepath.Base(path), ".sock")
		if strings.HasSuffix(name, ".exec") {
			continue
		}

		namespace, err := New(name).Get()
		if errors.Is(err, ErrNotRunning) {
			_ = os.Remove(path)
			_ = os.Remove(api.ExecSocketPath(name))
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}

		namespaces = append(namespaces, namespace)
	}

	slices.SortFunc(namespaces, func(a, b api.Namespace) int { return strings.Compare(a.Name, b.Name) })

	return namespaces, nil
}
