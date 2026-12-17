//go:build linux

package netns

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"os/signal"
	"runtime"
	"sync"
	"time"

	"golang.org/x/sys/unix"

	"github.com/orianna-ai/network-namespace/internal/api"
	"github.com/orianna-ai/network-namespace/internal/seqpacket"
	"github.com/orianna-ai/network-namespace/internal/sockdiag"
)

// HelperCommand is the hidden argument that makes the binary run as the helper.
const HelperCommand = "__helper"

// tapName is the name of the namespace's TAP device.
const tapName = "tap0"

// controlFD is the helper's end of the socket pair, passed as its first extra file.
const controlFD = 3

// RunHelper is the helper's main. It runs in new user, network, IPC and UTS namespaces, with
// CAP_NET_ADMIN as an ambient capability so that it can set up the network without being root, and
// as the subreaper of every command it starts. It brings the network up and tells the daemon
// whether it did, then serves the daemon: it runs commands without capabilities, and opens sockets
// inside the namespace. When the daemon goes away or tells it to end, it kills every process
// started inside, and exits. Commands inside don't inherit the socket the daemon talks to the
// helper over.
func RunHelper(arg string) int {
	slog.SetDefault(slog.New(slog.NewTextHandler(os.Stderr, nil)).With("process", "helper"))

	unix.CloseOnExec(controlFD)

	var options Options
	if err := json.Unmarshal([]byte(arg), &options); err != nil {
		return fail("read the options", err)
	}

	if err := unix.Prctl(unix.PR_SET_CHILD_SUBREAPER, 1, 0, 0, 0); err != nil {
		return fail("become the commands' subreaper", err)
	}

	tap, err := setupNetwork(options)
	if err != nil {
		return fail("set up the network", err)
	}

	if err := setupDNS(tapName, options.Resolvers, options.DNS); err != nil {
		slog.Warn("send DNS queries to the host's resolver", "err", err)
	}

	if err := seqpacket.Send(controlFD, response{}); err != nil {
		return api.ExitFailure
	}

	h := &helper{
		options: options,
		tap:     tap,
		execs:   make(chan execRequest),
		exits:   map[int]*os.File{},
	}

	return h.run()
}

// fail logs that the helper couldn't do `step`, tells the daemon why the namespace didn't start,
// and returns the helper's exit code.
func fail(step string, err error) int {
	slog.Error(step, "err", err)
	_ = seqpacket.Send(controlFD, response{Error: step + ": " + err.Error()})

	return api.ExitFailure
}

// helper is the state of the helper process.
type helper struct {
	// options are the namespace's options, as the daemon passed them.
	options Options

	// tap is the TAP device until the daemon takes it.
	tap *os.File

	// execs are the commands to run, which run's goroutine starts.
	execs chan execRequest

	// mu guards exits.
	mu sync.Mutex

	// exits are the exit sockets of the commands running, by pid. A pid is in it from when its
	// command starts until it's reaped, so while it's in it, it can't be reused.
	exits map[int]*os.File

	// fallback is the localhost fallback while it's on. Only the serving goroutine uses it.
	fallback *fallback
}

// execRequest is a command for run's goroutine to start.
type execRequest struct {
	// request is the exec request.
	request request

	// files are the command's stdin, stdout and stderr, and its exit socket.
	files []*os.File

	// reply is where the command's pid, or why it didn't start, goes.
	reply chan execReply
}

// execReply is how starting a command went.
type execReply struct {
	// pid is the command's pid.
	pid int

	// err is why the command didn't start.
	err error
}

// run serves the daemon until it goes away, which ends the namespace, or a signal ends the helper,
// and returns the helper's exit code. Commands are forked from its thread, which first drops the
// capabilities they mustn't inherit.
func (h *helper) run() int {
	runtime.LockOSThread()

	if err := dropCapabilities(); err != nil {
		slog.Error("drop capabilities", "err", err)
		return api.ExitFailure
	}

	signals := make(chan os.Signal, 8)
	signal.Notify(signals, unix.SIGCHLD, unix.SIGTERM, unix.SIGINT, unix.SIGHUP, unix.SIGQUIT)

	served := make(chan struct{})

	go func() {
		_ = h.serve()

		close(served)
	}()

	for {
		select {
		case <-served:
			h.end()

			return 0
		case e := <-h.execs:
			pid, err := h.exec(e.request, e.files)
			e.reply <- execReply{pid: pid, err: err}
		case sig := <-signals:
			if sig == unix.SIGCHLD {
				h.reap()
				continue
			}

			h.end()

			return api.SignalExit(sig.(unix.Signal))
		}
	}
}

// endSweeps is how many times end looks for processes left inside before it gives up.
const endSweeps = 100

// end kills every process started inside, as the namespace ends, and reaps them. As their
// subreaper, the helper is an ancestor of each, also of ones that daemonize or start their own
// session. It looks again until none is left, in case one forked while it killed, and gives up
// after endSweeps looks.
func (h *helper) end() {
	for range endSweeps {
		processes, err := descendants("/proc", os.Getpid())
		if err != nil {
			slog.Error("list the processes inside", "err", err)
		}

		h.reap()

		if len(processes) == 0 {
			return
		}

		for _, p := range processes {
			p.kill("/proc")
		}

		time.Sleep(10 * time.Millisecond)
	}

	slog.Error("processes inside outlived the namespace", "sweeps", endSweeps)
}

// serve answers the daemon's requests until the daemon goes away, and returns why it stopped. A
// request that fails gets its error and no files, so a file that failed to open never reaches
// sendmsg, whose EBADF would end the namespace.
func (h *helper) serve() error {
	for {
		var r request

		files, err := seqpacket.Receive(controlFD, &r)
		if err != nil {
			return err
		}

		passed, reply, err := h.handle(r, files)
		if err != nil {
			seqpacket.CloseFiles(passed)
			passed, reply = nil, response{Error: err.Error()}
			reply.Errno, _ = errors.AsType[unix.Errno](err)
		}

		sendErr := seqpacket.Send(controlFD, reply, passed...)
		seqpacket.CloseFiles(passed)

		if sendErr != nil {
			return sendErr
		}
	}
}

// handle carries out the request `r`, which passed `files`, and returns the files and response to
// send back. Only an exec keeps the files passed.
func (h *helper) handle(r request, files []*os.File) ([]*os.File, response, error) {
	if r.Op != opExec {
		seqpacket.CloseFiles(files)
	}

	switch r.Op {
	case opTap:
		return h.takeTap()
	case opExec:
		return h.startExec(r, files)
	case opSignal:
		return nil, response{}, h.signal(r.PID, unix.Signal(r.Signal))
	case opSocket:
		return passFile(openSocket(r.IPv6))
	case opListen:
		return passFile(listen(r.Address))
	case opListeners:
		return listListeners()
	case opFallback:
		return nil, response{}, h.setFallback(r.Enable)
	default:
		return nil, response{}, fmt.Errorf("unknown request %q", r.Op)
	}
}

// passFile is the reply that passes `file` back, or `err` if opening it failed.
func passFile(file *os.File, err error) ([]*os.File, response, error) {
	if err != nil {
		return nil, response{}, err
	}

	return []*os.File{file}, response{}, nil
}

// takeTap passes the TAP device back to the daemon, which can take it once.
func (h *helper) takeTap() ([]*os.File, response, error) {
	if h.tap == nil {
		return nil, response{}, errors.New("the TAP device was already passed")
	}

	tap := h.tap
	h.tap = nil

	return []*os.File{tap}, response{}, nil
}

// startExec has run's goroutine start the command `r` on `files`, its stdin, stdout, stderr and
// exit socket, and replies with its pid.
func (h *helper) startExec(r request, files []*os.File) ([]*os.File, response, error) {
	if len(files) != 4 {
		seqpacket.CloseFiles(files)
		return nil, response{}, fmt.Errorf("exec needs 4 files, got %d", len(files))
	}

	reply := make(chan execReply, 1)
	h.execs <- execRequest{request: r, files: files, reply: reply}

	result := <-reply

	return nil, response{PID: result.pid}, result.err
}

// listen opens a TCP socket listening on `address` inside, for the daemon to accept on.
func listen(address string) (*os.File, error) {
	l, err := net.Listen("tcp", address)
	if err != nil {
		return nil, err
	}
	defer l.Close()

	return l.(*net.TCPListener).File()
}

// listListeners replies with the listening TCP sockets inside.
func listListeners() ([]*os.File, response, error) {
	listeners, err := sockdiag.Listeners()
	if err != nil {
		return nil, response{}, err
	}

	return nil, response{Listeners: listeners}, nil
}

// openSocket opens an unconnected TCP socket, IPv6 if `ipv6` is set, for the daemon to connect
// from inside. It's marked, so that the NAT rule leaves it inside even before the fallback sees
// the port.
func openSocket(ipv6 bool) (*os.File, error) {
	family := unix.AF_INET
	if ipv6 {
		family = unix.AF_INET6
	}

	fd, err := unix.Socket(family, unix.SOCK_STREAM|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}

	if err := unix.SetsockoptInt(fd, unix.SOL_SOCKET, unix.SO_MARK, insideMark); err != nil {
		unix.Close(fd)
		return nil, err
	}

	return os.NewFile(uintptr(fd), "socket"), nil
}

// setFallback turns the localhost fallback on or off.
func (h *helper) setFallback(enable bool) error {
	switch {
	case enable && h.fallback == nil:
		f, err := startFallback(h.options)
		if err != nil {
			return err
		}

		h.fallback = f
	case !enable && h.fallback != nil:
		err := h.fallback.stop()
		h.fallback = nil

		return err
	}

	return nil
}

// exec starts a command on the files it was passed: stdin, stdout, stderr and its exit socket, and
// returns its pid. The exit socket stays open until reap writes the command's exit to it. The
// helper reaps its commands itself, so it releases the process once it has the pid; signal finds
// the command's process group by that pid.
func (h *helper) exec(r request, files []*os.File) (int, error) {
	defer seqpacket.CloseFiles(files[:3])

	process, err := start(r, files[:3])
	if err != nil {
		files[3].Close()
		return 0, err
	}

	pid := process.Pid

	h.mu.Lock()
	h.exits[pid] = files[3]
	h.mu.Unlock()

	_ = process.Release()

	return pid, nil
}

// reap collects every exited child, as a subreaper must, and reports the exits of the commands it
// ran. It holds mu while it reaps, so that signal can't send to a pid reaped since it looked.
func (h *helper) reap() {
	h.mu.Lock()
	defer h.mu.Unlock()

	for {
		var status unix.WaitStatus

		pid, err := unix.Wait4(-1, &status, unix.WNOHANG, nil)
		if err != nil || pid <= 0 {
			return
		}

		file, ok := h.exits[pid]
		if !ok {
			continue
		}

		delete(h.exits, pid)

		code := status.ExitStatus()
		if status.Signaled() {
			code = api.SignalExit(status.Signal())
		}

		_ = seqpacket.Send(int(file.Fd()), exit{Code: code})
		file.Close()
	}
}

// signal sends `sig` to the process group of `pid`, a command the helper ran, unless the command
// has exited and its pid may have been reused.
func (h *helper) signal(pid int, sig unix.Signal) error {
	h.mu.Lock()
	defer h.mu.Unlock()

	if _, ok := h.exits[pid]; !ok {
		return fmt.Errorf("process %d has exited", pid)
	}

	return unix.Kill(-pid, sig)
}
