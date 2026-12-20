//go:build linux

package client

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"time"

	"github.com/orianna-ai/network-namespace/internal/api"
	"github.com/orianna-ai/network-namespace/internal/paths"
)

// DaemonCommand is the hidden command Create runs in the background: the namespace's daemon. It
// reads its spec as JSON on stdin, and on its status pipe, StatusFD, writes why it failed to start
// or closes it once it serves its API.
const DaemonCommand = "__daemon"

// StatusFD is the daemon's end of its status pipe, the first file Create passes it after stdio.
const StatusFD = 3

// startTimeout is how long Create waits for a daemon to serve its API.
const startTimeout = 30 * time.Second

// Create adds `spec`'s routes to the running namespace `name` in `root`, or starts the namespace
// with `spec` if it isn't running. It holds the namespace's lock while it checks again and starts
// it, so when another create is starting it, this one waits, then adds `spec`'s routes to it.
func Create(
	ctx context.Context,
	root paths.RootDir,
	name string,
	spec api.NamespaceSpec,
) (api.Namespace, error) {
	change := New(root, name).AddRoutes

	namespace, err := change(ctx, spec)
	if !errors.Is(err, ErrNotRunning) {
		return namespace, err
	}

	unlock, err := lock(root.Namespace(name))
	if err != nil {
		return api.Namespace{}, err
	}
	defer unlock()

	namespace, err = change(ctx, spec)
	if !errors.Is(err, ErrNotRunning) {
		return namespace, err
	}

	return start(ctx, root, name, spec)
}

// Replace ends the namespace `name` in `root` if it's running, and starts it afresh with `spec`. It
// holds the namespace's lock from the end to the start, so concurrent replacements each replace the
// namespace the one before started.
func Replace(
	ctx context.Context,
	root paths.RootDir,
	name string,
	spec api.NamespaceSpec,
) (api.Namespace, error) {
	unlock, err := lock(root.Namespace(name))
	if err != nil {
		return api.Namespace{}, err
	}
	defer unlock()

	if err := New(root, name).end(ctx); err != nil && !errors.Is(err, ErrNotRunning) {
		return api.Namespace{}, err
	}

	return start(ctx, root, name, spec)
}

// start starts the namespace's daemon in the background, waits until it serves its API or says why
// it can't, and returns the namespace. If the daemon ends without saying why, the error is what it
// logged.
func start(
	ctx context.Context,
	root paths.RootDir,
	name string,
	spec api.NamespaceSpec,
) (api.Namespace, error) {
	logPath := root.Namespace(name).LogFile()

	log, logStart, err := openLog(logPath, name)
	if err != nil {
		return api.Namespace{}, err
	}
	defer log.Close()

	process, status, err := spawn(name, spec, log)
	if err != nil {
		return api.Namespace{}, err
	}

	if err := waitForStart(name, process, status, logPath); err != nil {
		return api.Namespace{}, err
	}

	namespace, err := New(root, name).Get(ctx)
	if errors.Is(err, ErrNotRunning) {
		why := readFrom(logPath, logStart)
		return api.Namespace{}, fmt.Errorf("%s failed to start: %s", name, why)
	}

	return namespace, err
}

// waitForStart waits until the daemon `process` of the namespace `name` closes its status pipe,
// and returns why it failed to start if it said. If that takes longer than startTimeout, it kills
// the daemon and points at its log at `logPath`.
func waitForStart(name string, process *os.Process, status <-chan string, logPath string) error {
	select {
	case why := <-status:
		if why != "" {
			return fmt.Errorf("%s failed to start: %s", name, why)
		}

		return nil
	case <-time.After(startTimeout):
		_ = process.Kill()

		return fmt.Errorf("%s didn't start within %s; see %s", name, startTimeout, logPath)
	}
}

// openLog opens the namespace's log at `path` to append to, and marks where this start begins. It
// returns the log and the offset the daemon's output starts at.
func openLog(path, name string) (*os.File, int64, error) {
	log, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		return nil, 0, err
	}

	header := fmt.Sprintf("--- %s: starting %s ---\n", time.Now().Format(time.RFC3339), name)
	if _, err := log.WriteString(header); err != nil {
		log.Close()
		return nil, 0, err
	}

	offset, err := log.Seek(0, io.SeekEnd)
	if err != nil {
		log.Close()
		return nil, 0, err
	}

	return log, offset, nil
}

// spawn runs this program again in its own session as the daemon of the namespace `name`, with
// `spec` on its stdin and its output in `log`. It returns the daemon's process, and a channel that
// gets what the daemon wrote on its status pipe once the pipe closes.
func spawn(name string, spec api.NamespaceSpec, log *os.File) (*os.Process, <-chan string, error) {
	specJSON, err := json.Marshal(spec)
	if err != nil {
		return nil, nil, err
	}

	self, err := os.Executable()
	if err != nil {
		return nil, nil, err
	}

	statusReader, statusWriter, err := os.Pipe()
	if err != nil {
		return nil, nil, err
	}

	// Runs this binary (os.Executable) again as the daemon.
	// nosemgrep: go.lang.security.audit.dangerous-exec-command.dangerous-exec-command
	daemon := exec.Command(self, DaemonCommand, "--", name)
	daemon.Stdin = bytes.NewReader(specJSON)
	daemon.Stdout, daemon.Stderr = log, log
	daemon.ExtraFiles = []*os.File{statusWriter}
	daemon.SysProcAttr = &syscall.SysProcAttr{Setsid: true}

	err = daemon.Start()

	statusWriter.Close()

	if err != nil {
		statusReader.Close()
		return nil, nil, err
	}

	return daemon.Process, readStatus(statusReader), nil
}

// readStatus reads `pipe` until the daemon closes it, then sends what it wrote: why it failed to
// start, or nothing if it started.
func readStatus(pipe *os.File) <-chan string {
	status := make(chan string, 1)

	go func() {
		defer pipe.Close()

		data, _ := io.ReadAll(pipe)
		status <- strings.TrimSpace(string(data))
	}()

	return status
}

// readFrom reads up to 1 MiB of the file at `path` from `offset` on, or says why it can't.
func readFrom(path string, offset int64) string {
	file, err := os.Open(path)
	if err != nil {
		return err.Error()
	}
	defer file.Close()

	data, err := io.ReadAll(io.NewSectionReader(file, offset, 1<<20))
	if err != nil {
		return err.Error()
	}

	return strings.TrimSpace(string(data))
}
