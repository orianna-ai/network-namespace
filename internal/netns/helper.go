//go:build linux

package netns

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/netip"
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

// helperConfig is what the daemon tells the helper on its command line.
type helperConfig struct {
	// Address is the namespace's address on its TAP device.
	Address netip.Prefix `json:"address"`

	// Gateway is the address the namespace routes through.
	Gateway netip.Addr `json:"gateway"`

	// MTU is the TAP device's MTU.
	MTU int `json:"mtu"`

	// TapName is the TAP device's name.
	TapName string `json:"tap_name"`

	// Fallback is where connections to 127.0.0.1 go, while the fallback is on, when nothing
	// inside listens on their port.
	Fallback netip.Addr `json:"fallback"`

	// Resolvers are the host's DNS resolvers on loopback addresses.
	Resolvers []netip.Addr `json:"resolvers"`

	// DNS is where DNS queries to Resolvers inside go.
	DNS netip.Addr `json:"dns"`
}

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

	var config helperConfig
	if err := json.Unmarshal([]byte(arg), &config); err != nil {
		slog.Error("read the helper's config", "err", err)
		_ = seqpacket.Send(controlFD, response{Error: "read the helper's config: " + err.Error()})

		return api.ExitFailure
	}

	if err := unix.Prctl(unix.PR_SET_CHILD_SUBREAPER, 1, 0, 0, 0); err != nil {
		slog.Error("become the commands' subreaper", "err", err)
		_ = seqpacket.Send(controlFD, response{Error: "become a subreaper: " + err.Error()})

		return 125
	}

	tap, err := setupNetwork(config)
	if err != nil {
		slog.Error("set up the network", "err", err)
		_ = seqpacket.Send(controlFD, response{Error: "set up the network: " + err.Error()})

		return api.ExitFailure
	}

	if err := setupDNS(config.TapName, config.Resolvers, config.DNS); err != nil {
		slog.Warn("send DNS queries to the host's resolver", "err", err)
	}

	if err := seqpacket.Send(controlFD, response{}); err != nil {
		return api.ExitFailure
	}

	h := &helper{config: config, tap: tap, execs: make(chan execRequest), exits: map[int]*os.File{}}

	return h.run()
}

// helper is the state of the helper process.
type helper struct {
	// config is what the daemon told the helper.
	config helperConfig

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
			_ = errors.As(err, &reply.Errno)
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
		if h.tap == nil {
			return nil, response{}, errors.New("the TAP device was already passed")
		}

		tap := h.tap
		h.tap = nil

		return []*os.File{tap}, response{}, nil

	case opExec:
		if len(files) != 4 {
			seqpacket.CloseFiles(files)
			return nil, response{}, fmt.Errorf("exec needs 4 files, got %d", len(files))
		}

		reply := make(chan execReply, 1)
		h.execs <- execRequest{request: r, files: files, reply: reply}

		result := <-reply

		return nil, response{PID: result.pid}, result.err

	case opSignal:
		return nil, response{}, h.signal(r.PID, unix.Signal(r.Signal))

	case opSocket:
		file, err := openSocket(r.IPv6)
		if err != nil {
			return nil, response{}, err
		}

		return []*os.File{file}, response{}, nil

	case opListen:
		l, err := net.Listen("tcp", r.Address)
		if err != nil {
			return nil, response{}, err
		}
		defer l.Close()

		file, err := l.(*net.TCPListener).File()
		if err != nil {
			return nil, response{}, err
		}

		return []*os.File{file}, response{}, nil

	case opListeners:
		listeners, err := sockdiag.Listeners()
		if err != nil {
			return nil, response{}, err
		}

		var result response
		for _, l := range listeners {
			result.Listeners = append(
				result.Listeners,
				listener{Address: l.Address.String(), Port: l.Port},
			)
		}

		return nil, result, nil

	case opFallback:
		return nil, response{}, h.setFallback(r.Enable)
	}

	return nil, response{}, fmt.Errorf("unknown request %q", r.Op)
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
		f, err := startFallback(h.config)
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
