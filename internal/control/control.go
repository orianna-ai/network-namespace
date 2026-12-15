// Package control serves a running namespace's API on Unix sockets, and calls it. Get, update and
// delete are HTTP on <name>.sock; exec passes the caller's stdin, stdout and stderr over the packet
// socket <name>.exec.sock.
package control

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
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/orianna-ai/network-namespace/internal/api"
	"github.com/orianna-ai/network-namespace/internal/seqpacket"
)

// Dir is where namespaces serve their APIs and write their logs.
func Dir() string {
	dir := os.Getenv("XDG_RUNTIME_DIR")
	if dir == "" {
		dir = os.TempDir()
	}

	return filepath.Join(dir, "network-namespace")
}

// SocketPath, ExecSocketPath and LogPath are the namespace `name`'s API sockets and log.
func SocketPath(name string) string     { return filepath.Join(Dir(), name+".sock") }
func ExecSocketPath(name string) string { return filepath.Join(Dir(), name+".exec.sock") }
func LogPath(name string) string        { return filepath.Join(Dir(), name+".log") }

var validName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,62}$`)

// ValidateName reports whether `name` can name a namespace.
func ValidateName(name string) error {
	if !validName.MatchString(name) {
		return fmt.Errorf("%q isn't a name: use up to 63 letters, digits, '.', '_' and '-'", name)
	}

	return nil
}

// Process is a command running in a namespace.
type Process interface {
	Wait() int
	Signal(sig syscall.Signal) error
}

// Backend is what the API serves.
type Backend interface {
	Get() api.NetworkNamespace
	Update(spec api.Spec) error
	Exec(command, env []string, dir string, stdio [3]*os.File) (Process, error)
	Delete()
}

// Serve serves `backend`'s API for the namespace `name` until the returned function is called.
func Serve(name string, backend Backend) (func(), error) {
	if err := os.MkdirAll(Dir(), 0o700); err != nil {
		return nil, err
	}

	path := SocketPath(name)
	if len(ExecSocketPath(name)) >= len(unix.RawSockaddrUnix{}.Path) {
		return nil, fmt.Errorf("%s is too long for a socket path: use a shorter name, or set XDG_RUNTIME_DIR to a shorter directory", ExecSocketPath(name))
	}

	if conn, err := net.Dial("unix", path); err == nil {
		conn.Close()
		return nil, fmt.Errorf("a namespace called %s is already running", name)
	}

	_ = os.Remove(path)
	_ = os.Remove(ExecSocketPath(name))

	execListener, err := net.ListenUnix("unixpacket", &net.UnixAddr{Name: ExecSocketPath(name), Net: "unixpacket"})
	if err != nil {
		return nil, err
	}

	listener, err := net.Listen("unix", path)
	if err != nil {
		execListener.Close()
		return nil, err
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/namespace", func(w http.ResponseWriter, r *http.Request) {
		reply(w, backend.Get(), nil)
	})
	mux.HandleFunc("PUT /v1/namespace/spec", func(w http.ResponseWriter, r *http.Request) {
		var spec api.Spec
		if err := json.NewDecoder(r.Body).Decode(&spec); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if err := backend.Update(spec); err != nil {
			reply(w, nil, err)
			return
		}
		reply(w, backend.Get(), nil)
	})
	mux.HandleFunc("DELETE /v1/namespace", func(w http.ResponseWriter, r *http.Request) {
		reply(w, struct{}{}, nil)
		go backend.Delete()
	})

	server := &http.Server{Handler: mux}
	go func() { _ = server.Serve(listener) }()

	go func() {
		for {
			conn, err := execListener.AcceptUnix()
			if err != nil {
				return
			}
			go serveExec(conn, backend)
		}
	}()

	return func() {
		server.Close()
		execListener.Close()
		_ = os.Remove(path)
		_ = os.Remove(ExecSocketPath(name))
	}, nil
}

func reply(w http.ResponseWriter, v any, err error) {
	w.Header().Set("Content-Type", "application/json")
	if err != nil {
		w.WriteHeader(http.StatusUnprocessableEntity)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
		return
	}
	_ = json.NewEncoder(w).Encode(v)
}

// execRequest starts a command; it carries the command's stdin, stdout and stderr.
type execRequest struct {
	Command []string `json:"command"`
	Env     []string `json:"env"`
	Dir     string   `json:"dir"`
}

// execMessage is the rest of an exec: the server says the command started or why not, then how it
// exited; the client sends signals for it.
type execMessage struct {
	Error    string `json:"error,omitempty"`
	Started  bool   `json:"started,omitempty"`
	Signal   int    `json:"signal,omitempty"`
	ExitCode *int   `json:"exit_code,omitempty"`
}

func serveExec(conn *net.UnixConn, backend Backend) {
	defer conn.Close()

	var request execRequest
	files, err := seqpacket.ReceiveUnix(conn, &request)
	if err != nil {
		return
	}

	if len(files) != 3 {
		seqpacket.Close(files)
		_ = seqpacket.SendUnix(conn, execMessage{Error: "exec needs stdin, stdout and stderr"})
		return
	}

	process, err := backend.Exec(request.Command, request.Env, request.Dir, [3]*os.File{files[0], files[1], files[2]})
	seqpacket.Close(files)
	if err != nil {
		_ = seqpacket.SendUnix(conn, execMessage{Error: err.Error()})
		return
	}

	if err := seqpacket.SendUnix(conn, execMessage{Started: true}); err != nil {
		_ = process.Signal(syscall.SIGHUP)
	}

	// Pass on the client's signals, and hang up on the command if the client goes away.
	exited := make(chan struct{})
	go func() {
		for {
			var message execMessage
			if _, err := seqpacket.ReceiveUnix(conn, &message); err != nil {
				select {
				case <-exited:
				default:
					_ = process.Signal(syscall.SIGHUP)
				}
				return
			}
			if message.Signal != 0 {
				_ = process.Signal(syscall.Signal(message.Signal))
			}
		}
	}()

	code := process.Wait()
	close(exited)
	_ = seqpacket.SendUnix(conn, execMessage{ExitCode: &code})
}

// Client calls a running namespace's API.
type Client struct {
	name string
	http *http.Client
}

// NewClient returns a client for the namespace `name`.
func NewClient(name string) *Client {
	path := SocketPath(name)

	return &Client{name: name, http: &http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var dialer net.Dialer
			return dialer.DialContext(ctx, "unix", path)
		},
	}}}
}

// Get describes the namespace.
func (c *Client) Get() (api.NetworkNamespace, error) {
	var namespace api.NetworkNamespace
	return namespace, c.call(http.MethodGet, "/v1/namespace", nil, &namespace)
}

// Update changes the namespace's spec, and returns the namespace as it is then.
func (c *Client) Update(spec api.Spec) (api.NetworkNamespace, error) {
	var namespace api.NetworkNamespace
	return namespace, c.call(http.MethodPut, "/v1/namespace/spec", spec, &namespace)
}

// Delete ends the namespace, and waits until it has.
func (c *Client) Delete() error {
	if err := c.call(http.MethodDelete, "/v1/namespace", nil, nil); err != nil {
		return err
	}

	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(SocketPath(c.name)); errors.Is(err, os.ErrNotExist) {
			return nil
		}
		time.Sleep(20 * time.Millisecond)
	}

	return fmt.Errorf("%s didn't end within 10s", c.name)
}

// Exec runs `command` in the namespace on the caller's stdin, stdout and stderr, passes on the
// caller's signals, and returns its exit code.
func (c *Client) Exec(command []string) (int, error) {
	conn, err := net.DialUnix("unixpacket", nil, &net.UnixAddr{Name: ExecSocketPath(c.name), Net: "unixpacket"})
	if err != nil {
		return 0, notRunning(c.name, err)
	}
	defer conn.Close()

	dir, err := os.Getwd()
	if err != nil {
		return 0, err
	}

	request := execRequest{Command: command, Env: os.Environ(), Dir: dir}
	if err := seqpacket.SendUnix(conn, request, os.Stdin, os.Stdout, os.Stderr); err != nil {
		return 0, err
	}

	var started execMessage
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
			_ = seqpacket.SendUnix(conn, execMessage{Signal: int(sig.(syscall.Signal))})
		}
	}()

	for {
		var message execMessage
		if _, err := seqpacket.ReceiveUnix(conn, &message); err != nil {
			return 0, fmt.Errorf("lost %s before the command exited: %w", c.name, err)
		}
		if message.ExitCode != nil {
			return *message.ExitCode, nil
		}
	}
}

func (c *Client) call(method, path string, body, result any) error {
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
func List() ([]api.NetworkNamespace, error) {
	paths, err := filepath.Glob(filepath.Join(Dir(), "*.sock"))
	if err != nil {
		return nil, err
	}

	namespaces := []api.NetworkNamespace{}

	for _, path := range paths {
		name := strings.TrimSuffix(filepath.Base(path), ".sock")
		if strings.HasSuffix(name, ".exec") {
			continue
		}

		namespace, err := NewClient(name).Get()
		if errors.Is(err, ErrNotRunning) {
			_ = os.Remove(path)
			_ = os.Remove(ExecSocketPath(name))
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}

		namespaces = append(namespaces, namespace)
	}

	slices.SortFunc(namespaces, func(a, b api.NetworkNamespace) int { return strings.Compare(a.Name, b.Name) })

	return namespaces, nil
}
