package netns

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/netip"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"syscall"

	"github.com/vishvananda/netlink"
	"golang.org/x/sys/unix"

	"github.com/orianna-ai/network-namespace/internal/seqpacket"
	"github.com/orianna-ai/network-namespace/internal/sockdiag"
)

// HelperCommand is the hidden argument that makes the binary run as the helper.
const HelperCommand = "__helper"

// helperConfig is what the daemon tells the helper on its command line.
type helperConfig struct {
	Address  netip.Prefix `json:"address"`
	Gateway  netip.Addr   `json:"gateway"`
	MTU      int          `json:"mtu"`
	TapName  string       `json:"tap_name"`
	Fallback netip.Addr   `json:"fallback"`

	// Resolvers are the host's DNS resolvers on loopback addresses.
	Resolvers []netip.Addr `json:"resolvers"`

	// DNS is where DNS queries to Resolvers inside go.
	DNS netip.Addr `json:"dns"`
}

// controlFD is the helper's end of the socket pair, passed as its first extra file.
const controlFD = 3

// RunHelper is the helper's main. It runs as pid 1 of new user, network, pid, IPC and UTS
// namespaces, with CAP_NET_ADMIN as an ambient capability so that it can set up the network
// without being root. It brings the network up, then serves the daemon: it runs commands
// without the capability, and opens sockets inside the namespace. When the daemon goes away,
// so does the helper, and with it every process in the namespace.
func RunHelper(arg string) int {
	slog.SetDefault(slog.New(slog.NewTextHandler(os.Stderr, nil)).With("process", "helper"))

	var config helperConfig
	if err := json.Unmarshal([]byte(arg), &config); err != nil {
		slog.Error("read the helper's config", "err", err)
		return 125
	}

	tap, err := setUpNetwork(config)
	if err != nil {
		slog.Error("set up the network", "err", err)
		return 125
	}

	if err := setUpDNS(config.TapName, config.Resolvers, config.DNS); err != nil {
		slog.Warn("send DNS queries to the host's resolver", "err", err)
	}

	h := &helper{config: config, tap: tap, execs: make(chan execRequest), exits: map[int]*os.File{}}

	return h.run()
}

type helper struct {
	config helperConfig
	tap    *os.File
	execs  chan execRequest

	// exits are the exit sockets of the commands running, by pid. Only run's goroutine uses them.
	exits map[int]*os.File

	// fallback is the localhost fallback while it's on. Only the serving goroutine uses it.
	fallback *fallback
}

type execRequest struct {
	request request
	files   []*os.File
	reply   chan execReply
}

type execReply struct {
	pid int
	err error
}

func (h *helper) run() int {
	// Commands are forked from this thread, which drops the capabilities they mustn't inherit.
	runtime.LockOSThread()

	if err := unix.Prctl(unix.PR_CAP_AMBIENT, unix.PR_CAP_AMBIENT_CLEAR_ALL, 0, 0, 0); err != nil {
		slog.Error("drop capabilities", "err", err)
		return 125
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
			// The daemon is gone, so the namespace goes with it.
			return 0
		case e := <-h.execs:
			pid, err := h.exec(e.request, e.files)
			e.reply <- execReply{pid: pid, err: err}
		case sig := <-signals:
			if sig == unix.SIGCHLD {
				h.reap()
				continue
			}

			return 128 + int(sig.(syscall.Signal))
		}
	}
}

// exec starts a command on the files it was passed: stdin, stdout, stderr and its exit socket.
func (h *helper) exec(r request, files []*os.File) (int, error) {
	defer seqpacket.Close(files[:3])

	if len(r.Command) == 0 {
		files[3].Close()
		return 0, errors.New("no command")
	}

	path := r.Command[0]
	if filepath.Base(path) == path {
		found, err := lookPath(path, r.Env)
		if err != nil {
			files[3].Close()
			return 0, err
		}

		path = found
	}

	process, err := os.StartProcess(path, r.Command, &os.ProcAttr{
		Dir:   r.Dir,
		Env:   r.Env,
		Files: files[:3],
		Sys:   &syscall.SysProcAttr{Setpgid: true},
	})
	if err != nil {
		files[3].Close()
		return 0, err
	}

	// Release sets process.Pid to -1, and signals go to the command's process group by its pid.
	pid := process.Pid
	h.exits[pid] = files[3]
	_ = process.Release()

	return pid, nil
}

// reap collects every exited child, as pid 1 must, and reports the exits of the commands it ran.
func (h *helper) reap() {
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
			code = 128 + int(status.Signal())
		}

		_ = seqpacket.Send(int(file.Fd()), exit{Code: code})
		file.Close()
	}
}

func (h *helper) serve() error {
	for {
		var r request

		files, err := seqpacket.Receive(controlFD, &r)
		if err != nil {
			return err
		}

		passed, result, err := h.handle(r, files)

		reply := result
		if err != nil {
			reply = response{Error: err.Error()}
			_ = errors.As(err, &reply.Errno)
		}

		sendErr := seqpacket.Send(controlFD, reply, passed...)
		seqpacket.Close(passed)

		if sendErr != nil {
			return sendErr
		}
	}
}

func (h *helper) handle(r request, files []*os.File) ([]*os.File, response, error) {
	if r.Op != opExec {
		seqpacket.Close(files)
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
			seqpacket.Close(files)
			return nil, response{}, fmt.Errorf("exec needs 4 files, got %d", len(files))
		}

		reply := make(chan execReply, 1)
		h.execs <- execRequest{request: r, files: files, reply: reply}

		result := <-reply

		return nil, response{Pid: result.pid}, result.err

	case opSignal:
		return nil, response{}, unix.Kill(-r.Pid, syscall.Signal(r.Signal))

	case opDial:
		// Marked, so that the NAT rule leaves it inside even before the fallback sees the port.
		dialer := net.Dialer{Control: func(_, _ string, c syscall.RawConn) error {
			var markErr error

			err := c.Control(func(fd uintptr) {
				markErr = unix.SetsockoptInt(int(fd), unix.SOL_SOCKET, unix.SO_MARK, insideMark)
			})

			return errors.Join(err, markErr)
		}}

		conn, err := dialer.Dial(
			"tcp",
			netip.AddrPortFrom(netip.AddrFrom4([4]byte{127, 0, 0, 1}), r.Port).String(),
		)
		if err != nil {
			conn, err = dialer.Dial(
				"tcp",
				netip.AddrPortFrom(netip.IPv6Loopback(), r.Port).String(),
			)
		}

		if err != nil {
			return nil, response{}, err
		}

		defer conn.Close()

		file, err := conn.(*net.TCPConn).File()

		return []*os.File{file}, response{}, err

	case opListen:
		l, err := net.Listen("tcp", r.Address)
		if err != nil {
			return nil, response{}, err
		}
		defer l.Close()

		file, err := l.(*net.TCPListener).File()

		return []*os.File{file}, response{}, err

	case opListeners:
		listeners, err := sockdiag.Sockets()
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

// setUpNetwork brings up loopback and a TAP device with a default route through the gateway, and
// returns the TAP device for the daemon to serve.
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
			return netlink.RouteAdd(
				&netlink.Route{LinkIndex: link.Attrs().Index, Gw: config.Gateway.AsSlice()},
			)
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

	notExecutable := ""

	for _, dir := range filepath.SplitList(path) {
		if dir == "" {
			dir = "."
		}

		candidate := filepath.Join(dir, name)

		info, err := os.Stat(candidate)
		if err != nil || info.IsDir() {
			continue
		}

		if info.Mode()&0o111 != 0 {
			return candidate, nil
		}

		notExecutable = cmp.Or(notExecutable, candidate)
	}

	if notExecutable != "" {
		return "", fmt.Errorf("%s: not executable (%w)", notExecutable, unix.EACCES)
	}

	return "", fmt.Errorf("%s: not found on PATH (%w)", name, unix.ENOENT)
}
