// Package control serves a running namespace's API on a Unix socket, and calls it.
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
	"path/filepath"
	"strconv"

	"github.com/orianna-ai/network-namespace/internal/forward"
)

// Status describes a running namespace.
type Status struct {
	Name     string            `json:"name"`
	Pid      int               `json:"pid"`
	Address  string            `json:"address"`
	Forwards []forward.Forward `json:"forwards"`
	Reverses []forward.Reverse `json:"reverses"`
}

// ForwardRequest asks for a host port that reaches Port inside the namespace.
type ForwardRequest struct {
	HostAddress string `json:"host_address,omitempty"`
	HostPort    uint16 `json:"host_port,omitempty"`
	Port        uint16 `json:"port"`
}

// ReverseRequest asks for Port inside the namespace to reach HostPort on the host.
type ReverseRequest struct {
	Port     uint16 `json:"port"`
	HostPort uint16 `json:"host_port"`
}

// Ports lists the ports listening inside the namespace.
type Ports struct {
	Ports []uint16 `json:"ports"`
}

// Backend is what the API serves.
type Backend interface {
	Status() Status
	Ports() ([]uint16, error)
	AddForward(ForwardRequest) (forward.Forward, error)
	RemoveForward(hostPort uint16) error
	AddReverse(ReverseRequest) (forward.Reverse, error)
	RemoveReverse(port uint16) error
}

// SocketPath is where the namespace called name serves its API.
func SocketPath(name string) string {
	dir := os.Getenv("XDG_RUNTIME_DIR")
	if dir == "" {
		dir = os.TempDir()
	}
	return filepath.Join(dir, "network-namespace", name+".sock")
}

// Serve serves backend's API on the socket at path until the returned function is called.
func Serve(path string, backend Backend) (func(), error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	if conn, err := net.Dial("unix", path); err == nil {
		conn.Close()
		return nil, fmt.Errorf("%s is in use: is a namespace of that name already running?", path)
	}
	os.Remove(path)

	listener, err := net.Listen("unix", path)
	if err != nil {
		return nil, err
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/status", func(w http.ResponseWriter, r *http.Request) {
		reply(w, backend.Status(), nil)
	})
	mux.HandleFunc("GET /v1/ports", func(w http.ResponseWriter, r *http.Request) {
		ports, err := backend.Ports()
		reply(w, Ports{Ports: ports}, err)
	})
	mux.HandleFunc("GET /v1/forwards", func(w http.ResponseWriter, r *http.Request) {
		reply(w, backend.Status().Forwards, nil)
	})
	mux.HandleFunc("POST /v1/forwards", func(w http.ResponseWriter, r *http.Request) {
		var request ForwardRequest
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		forward, err := backend.AddForward(request)
		reply(w, forward, err)
	})
	mux.HandleFunc("DELETE /v1/forwards/{host_port}", func(w http.ResponseWriter, r *http.Request) {
		hostPort, err := strconv.ParseUint(r.PathValue("host_port"), 10, 16)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		reply(w, struct{}{}, backend.RemoveForward(uint16(hostPort)))
	})
	mux.HandleFunc("GET /v1/reverses", func(w http.ResponseWriter, r *http.Request) {
		reply(w, backend.Status().Reverses, nil)
	})
	mux.HandleFunc("POST /v1/reverses", func(w http.ResponseWriter, r *http.Request) {
		var request ReverseRequest
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		reverse, err := backend.AddReverse(request)
		reply(w, reverse, err)
	})
	mux.HandleFunc("DELETE /v1/reverses/{port}", func(w http.ResponseWriter, r *http.Request) {
		port, err := strconv.ParseUint(r.PathValue("port"), 10, 16)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		reply(w, struct{}{}, backend.RemoveReverse(uint16(port)))
	})

	server := &http.Server{Handler: mux}
	go func() { _ = server.Serve(listener) }()
	return func() {
		server.Close()
		os.Remove(path)
	}, nil
}

func reply(w http.ResponseWriter, v any, err error) {
	w.Header().Set("Content-Type", "application/json")
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
		return
	}
	_ = json.NewEncoder(w).Encode(v)
}

// Client calls a running namespace's API.
type Client struct {
	http *http.Client
}

// NewClient returns a client for the socket at path.
func NewClient(path string) *Client {
	return &Client{http: &http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var dialer net.Dialer
			return dialer.DialContext(ctx, "unix", path)
		},
	}}}
}

// Status describes the namespace.
func (c *Client) Status() (Status, error) {
	var status Status
	return status, c.call(http.MethodGet, "/v1/status", nil, &status)
}

// Ports lists the ports listening inside the namespace.
func (c *Client) Ports() ([]uint16, error) {
	var ports Ports
	return ports.Ports, c.call(http.MethodGet, "/v1/ports", nil, &ports)
}

// AddForward adds a forward.
func (c *Client) AddForward(request ForwardRequest) (forward.Forward, error) {
	var f forward.Forward
	return f, c.call(http.MethodPost, "/v1/forwards", request, &f)
}

// RemoveForward removes the forward on `hostPort`.
func (c *Client) RemoveForward(hostPort uint16) error {
	return c.call(http.MethodDelete, "/v1/forwards/"+strconv.Itoa(int(hostPort)), nil, nil)
}

// AddReverse adds a reverse.
func (c *Client) AddReverse(request ReverseRequest) (forward.Reverse, error) {
	var r forward.Reverse
	return r, c.call(http.MethodPost, "/v1/reverses", request, &r)
}

// RemoveReverse removes the reverse of `port`.
func (c *Client) RemoveReverse(port uint16) error {
	return c.call(http.MethodDelete, "/v1/reverses/"+strconv.Itoa(int(port)), nil, nil)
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
		return err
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
