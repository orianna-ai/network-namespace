package server

import (
	"net/http"
	"os"

	"github.com/orianna-ai/network-namespace/internal/daemon"
	"github.com/orianna-ai/network-namespace/internal/paths"
)

// Serve serves `d`'s API for the namespace `name` in `root` until the returned function is called.
// On macOS, exec runs its command itself, so there's no exec socket.
func Serve(root, name string, d *daemon.Daemon) (func(), error) {
	if err := os.MkdirAll(paths.NamespaceDir(root, name), 0o700); err != nil {
		return nil, err
	}

	path := paths.APISocket(root, name)
	if err := removeStale(name, path, paths.ExecSocket(root, name)); err != nil {
		return nil, err
	}

	listener, socket, err := listen("unix", path)
	if err != nil {
		return nil, err
	}

	server := &http.Server{Handler: handler(d), ReadHeaderTimeout: requestTimeout}
	go func() { _ = server.Serve(listener) }()

	return func() {
		removeIfSame(path, socket)
		server.Close()
	}, nil
}
