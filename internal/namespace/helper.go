package namespace

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"sync"
	"syscall"
	"time"

	"github.com/vishvananda/netlink"
	"golang.org/x/sys/unix"

	"github.com/orianna-ai/network-namespace/internal/procnet"
)

// HelperCommand is the hidden argument that makes the binary run as the helper.
const HelperCommand = "__helper"

// helperConfig is what the supervisor tells the helper on its command line.
type helperConfig struct {
	Command []string     `json:"command"`
	Dir     string       `json:"dir,omitempty"`
	Address netip.Prefix `json:"address"`
	Gateway netip.Addr   `json:"gateway"`
	MTU     int          `json:"mtu"`
	TapName string       `json:"tap_name"`

	// Fallback, when valid, is where connections to ports nothing listens on at 127.0.0.1 inside go.
	Fallback netip.Addr `json:"fallback"`
}

// controlFD is the helper's end of the socket pair, passed as its first extra file.
const controlFD = 3

// RunHelper is the helper's main. It runs as pid 1 of new user, network, pid, IPC and UTS
// namespaces, with CAP_NET_ADMIN as an ambient capability so that it can set up the network
// without being root. It brings the network up, starts the command without the capability when
// the supervisor asks, and opens sockets inside the namespace for the supervisor until the
// command exits. Its own exit then ends every process left in the namespace.
func RunHelper(arg string) int {
	var config helperConfig
	if err := json.Unmarshal([]byte(arg), &config); err != nil {
		fmt.Fprintf(os.Stderr, "network-namespace: helper: %v\n", err)
		return 125
	}

	tap, err := setUpNetwork(config)
	if err != nil {
		fmt.Fprintf(os.Stderr, "network-namespace: set up the network: %v\n", err)
		return 125
	}

	if config.Fallback.IsValid() {
		f, err := setUpFallback(config.TapName, config.Fallback)
		if err != nil {
			fmt.Fprintf(os.Stderr, "network-namespace: fall back to the host's localhost: %v\n", err)
			return 125
		}

		if err := f.sync(); err != nil {
			fmt.Fprintf(os.Stderr, "network-namespace: fall back to the host's localhost: %v\n", err)
			return 125
		}

		go f.run()
	}

	h := &helper{config: config, tap: tap, starts: make(chan startRequest), started: make(chan struct{})}
	return h.run()
}

type helper struct {
	config helperConfig
	tap    *os.File
	starts chan startRequest

	// started is closed once the supervisor has been told the command started.
	started     chan struct{}
	startedOnce sync.Once

	// pid is the command's, set and read only by run's goroutine.
	pid int
}

type startRequest struct {
	env   []string
	reply chan error
}

func (h *helper) run() int {
	signals := make(chan os.Signal, 8)
	signal.Notify(signals, unix.SIGCHLD, unix.SIGTERM, unix.SIGINT, unix.SIGHUP, unix.SIGQUIT)

	requests := make(chan error, 1)
	go func() { requests <- h.serve() }()

	for {
		select {
		case err := <-requests:
			// The supervisor is gone, so nothing can reach the command any more.
			if err != nil && h.pid == 0 {
				return 125
			}
			requests = nil
		case start := <-h.starts:
			if h.pid != 0 {
				start.reply <- errors.New("the command already started")
			} else {
				start.reply <- h.start(start.env)
			}
		case sig := <-signals:
			if sig == unix.SIGCHLD {
				if code, done := h.reap(); done {
					// A command that exits at once can finish before the supervisor hears that it
					// started, which it would take for a failure to start.
					select {
					case <-h.started:
					case <-time.After(time.Second):
					}
					return code
				}
				continue
			}
			if h.pid != 0 {
				_ = unix.Kill(-h.pid, sig.(syscall.Signal))
			} else {
				return 128 + int(sig.(syscall.Signal))
			}
		}
	}
}

// reap collects every exited child, as pid 1 must, and reports the command's exit.
func (h *helper) reap() (int, bool) {
	for {
		var status unix.WaitStatus
		pid, err := unix.Wait4(-1, &status, unix.WNOHANG, nil)
		if err != nil || pid <= 0 {
			return 0, false
		}
		if pid != h.pid || h.pid == 0 {
			continue
		}
		if status.Signaled() {
			return 128 + int(status.Signal()), true
		}
		return status.ExitStatus(), true
	}
}

func (h *helper) serve() error {
	for {
		var r request
		file, err := receive(controlFD, &r)
		if err != nil {
			return err
		}
		if file != nil {
			file.Close()
		}

		passed, result, err := h.handle(r)
		reply := result
		if err != nil {
			reply = response{Error: err.Error()}
		}
		sendErr := send(controlFD, reply, passed)
		if passed != nil {
			passed.Close()
		}
		if r.Op == opStart && err == nil {
			h.startedOnce.Do(func() { close(h.started) })
		}
		if sendErr != nil {
			return sendErr
		}
	}
}

func (h *helper) handle(r request) (*os.File, response, error) {
	switch r.Op {
	case opTap:
		if h.tap == nil {
			return nil, response{}, errors.New("the TAP device was already passed")
		}
		tap := h.tap
		h.tap = nil
		return tap, response{}, nil

	case opStart:
		reply := make(chan error, 1)
		h.starts <- startRequest{env: r.Env, reply: reply}
		return nil, response{}, <-reply

	case opDial:
		// Marked, so that the NAT rule leaves it inside even before the fallback sees the port.
		dialer := net.Dialer{Control: func(_, _ string, c syscall.RawConn) error {
			var markErr error
			err := c.Control(func(fd uintptr) {
				markErr = unix.SetsockoptInt(int(fd), unix.SOL_SOCKET, unix.SO_MARK, insideMark)
			})
			return errors.Join(err, markErr)
		}}
		conn, err := dialer.Dial("tcp", netip.AddrPortFrom(netip.AddrFrom4([4]byte{127, 0, 0, 1}), r.Port).String())
		if err != nil {
			conn, err = dialer.Dial("tcp", netip.AddrPortFrom(netip.IPv6Loopback(), r.Port).String())
		}
		if err != nil {
			return nil, response{}, err
		}
		defer conn.Close()
		file, err := conn.(*net.TCPConn).File()
		return file, response{}, err

	case opListen:
		l, err := net.Listen("tcp", r.Address)
		if err != nil {
			return nil, response{}, err
		}
		defer l.Close()
		file, err := l.(*net.TCPListener).File()
		return file, response{}, err

	case opListeners:
		listeners, err := procnet.Listeners("/proc/self/net")
		if err != nil {
			return nil, response{}, err
		}
		var result response
		for _, l := range listeners {
			result.Listeners = append(result.Listeners, listener{Address: l.Address.String(), Port: l.Port})
		}
		return nil, result, nil
	}
	return nil, response{}, fmt.Errorf("unknown request %q", r.Op)
}

func (h *helper) start(env []string) error {
	// The command must not inherit CAP_NET_ADMIN. Capabilities belong to threads, and a child
	// inherits them from the thread that forks it, so clear them on this one and fork from it.
	runtime.LockOSThread()
	if err := unix.Prctl(unix.PR_CAP_AMBIENT, unix.PR_CAP_AMBIENT_CLEAR_ALL, 0, 0, 0); err != nil {
		return fmt.Errorf("drop capabilities: %w", err)
	}

	path := h.config.Command[0]
	if filepath.Base(path) == path {
		found, err := lookPath(path, env)
		if err != nil {
			return err
		}
		path = found
	}

	process, err := os.StartProcess(path, h.config.Command, &os.ProcAttr{
		Dir:   h.config.Dir,
		Env:   env,
		Files: []*os.File{os.Stdin, os.Stdout, os.Stderr},
		Sys:   &syscall.SysProcAttr{Setpgid: true},
	})
	if err != nil {
		return err
	}
	h.pid = process.Pid
	_ = process.Release()
	return nil
}

// setUpNetwork brings up loopback and a TAP device with a default route through the gateway, and
// returns the TAP device for the supervisor to serve.
func setUpNetwork(config helperConfig) (*os.File, error) {
	lo, err := netlink.LinkByName("lo")
	if err != nil {
		return nil, err
	}
	if err := netlink.LinkSetUp(lo); err != nil {
		return nil, fmt.Errorf("bring up lo: %w", err)
	}

	tap, err := openTap(config.TapName)
	if err != nil {
		return nil, err
	}

	link, err := netlink.LinkByName(config.TapName)
	if err != nil {
		tap.Close()
		return nil, err
	}
	steps := []func() error{
		func() error { return netlink.LinkSetMTU(link, config.MTU) },
		func() error {
			return netlink.AddrAdd(link, &netlink.Addr{IPNet: &net.IPNet{
				IP:   config.Address.Addr().AsSlice(),
				Mask: net.CIDRMask(config.Address.Bits(), 32),
			}})
		},
		func() error { return netlink.LinkSetUp(link) },
		func() error {
			return netlink.RouteAdd(&netlink.Route{LinkIndex: link.Attrs().Index, Gw: config.Gateway.AsSlice()})
		},
	}
	for _, step := range steps {
		if err := step(); err != nil {
			tap.Close()
			return nil, fmt.Errorf("configure %s: %w", config.TapName, err)
		}
	}
	return tap, nil
}

func openTap(name string) (*os.File, error) {
	fd, err := unix.Open("/dev/net/tun", unix.O_RDWR|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, fmt.Errorf("open /dev/net/tun: %w", err)
	}
	ifr, err := unix.NewIfreq(name)
	if err != nil {
		unix.Close(fd)
		return nil, err
	}
	ifr.SetUint16(unix.IFF_TAP | unix.IFF_NO_PI)
	if err := unix.IoctlIfreq(fd, unix.TUNSETIFF, ifr); err != nil {
		unix.Close(fd)
		return nil, fmt.Errorf("create %s: %w", name, err)
	}
	return os.NewFile(uintptr(fd), name), nil
}

// lookPath finds name on the PATH in env, the command's environment rather than the helper's.
func lookPath(name string, env []string) (string, error) {
	path := "/usr/local/bin:/usr/bin:/bin"
	for _, kv := range env {
		if len(kv) > 5 && kv[:5] == "PATH=" {
			path = kv[5:]
		}
	}
	for _, dir := range filepath.SplitList(path) {
		if dir == "" {
			dir = "."
		}
		candidate := filepath.Join(dir, name)
		if info, err := os.Stat(candidate); err == nil && !info.IsDir() && info.Mode()&0o111 != 0 {
			return candidate, nil
		}
	}
	return "", fmt.Errorf("%s: not found on PATH", name)
}
