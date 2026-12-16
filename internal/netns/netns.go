//go:build linux

// Package netns runs network namespaces. The calling process, the daemon, stays in its own
// namespaces; a helper it starts in new ones sets up the network, runs commands, and opens
// sockets inside for the daemon on request. A multithreaded Go process can't enter a user
// namespace itself, so this is how the daemon reaches inside.
package netns

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"runtime"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/orianna-ai/network-namespace/internal/api"
	"github.com/orianna-ai/network-namespace/internal/seqpacket"
	"github.com/orianna-ai/network-namespace/internal/sockdiag"
)

// Options configure a namespace.
type Options struct {
	// Address is the namespace's address on its TAP device.
	Address netip.Prefix

	// Gateway is the address the namespace routes through.
	Gateway netip.Addr

	// MTU is the TAP device's MTU.
	MTU int

	// LocalhostFallback is where connections to 127.0.0.1 inside go, while the fallback is on,
	// when nothing inside listens on their port: an address on the gateway's side of the link.
	LocalhostFallback netip.Addr

	// Resolvers are the host's DNS resolvers on loopback addresses, which inside are the
	// namespace's own.
	Resolvers []netip.Addr

	// DNS is where DNS queries to Resolvers inside go: an address on the gateway's side of the
	// link.
	DNS netip.Addr
}

// dialTimeout is how long Dial waits for a connection inside.
const dialTimeout = 5 * time.Second

// Namespace is a running namespace.
type Namespace struct {
	// helper is the helper process, which every command inside descends from.
	helper *exec.Cmd

	// conn is the daemon's end of the socket pair it talks to the helper over.
	conn *os.File

	// mu serializes calls to the helper, and guards conn.
	mu sync.Mutex

	// done is closed when the helper has exited.
	done chan struct{}
}

// Start starts the helper in new namespaces, and waits until it has set up the network.
func Start(options Options) (*Namespace, error) {
	config, err := json.Marshal(helperConfig{
		Address:   options.Address,
		Gateway:   options.Gateway,
		MTU:       options.MTU,
		TapName:   "tap0",
		Fallback:  options.LocalhostFallback,
		Resolvers: options.Resolvers,
		DNS:       options.DNS,
	})
	if err != nil {
		return nil, err
	}

	fds, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_SEQPACKET|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}

	conn := os.NewFile(uintptr(fds[0]), "daemon")

	child := os.NewFile(uintptr(fds[1]), "helper")
	defer child.Close()

	self, err := os.Executable()
	if err != nil {
		conn.Close()
		return nil, err
	}

	n := &Namespace{
		helper: helperCommand(self, config, child),
		conn:   conn,
		done:   make(chan struct{}),
	}

	if err := n.startHelper(); err != nil {
		conn.Close()
		return nil, fmt.Errorf("start the helper: %w", err)
	}

	if err := n.waitReady(); err != nil {
		n.Close()
		return nil, err
	}

	return n, nil
}

// helperCommand runs the helper, `self` with `config`, in new user, network, IPC and UTS
// namespaces, with `child` as its first extra file. The user namespace maps only the caller's uid
// and gid, and the helper gets SIGTERM, which ends the namespace, if the thread that starts it
// exits.
func helperCommand(self string, config []byte, child *os.File) *exec.Cmd {
	helper := exec.Command(self, HelperCommand, string(config))
	helper.Stdout, helper.Stderr = os.Stderr, os.Stderr
	helper.ExtraFiles = []*os.File{child}
	helper.SysProcAttr = &syscall.SysProcAttr{
		Cloneflags: unix.CLONE_NEWUSER | unix.CLONE_NEWNET | unix.CLONE_NEWIPC |
			unix.CLONE_NEWUTS,
		UidMappings: []syscall.SysProcIDMap{
			{ContainerID: os.Getuid(), HostID: os.Getuid(), Size: 1},
		},
		GidMappings: []syscall.SysProcIDMap{
			{ContainerID: os.Getgid(), HostID: os.Getgid(), Size: 1},
		},
		GidMappingsEnableSetgroups: false,
		AmbientCaps:                []uintptr{unix.CAP_NET_ADMIN},
		Pdeathsig:                  unix.SIGTERM,
	}

	return helper
}

// startHelper starts the helper from a thread that never exits, as Pdeathsig fires when the thread
// that started it exits, not the process. Once the helper exits, it closes done, then conn: no
// call starts once done is closed, and none is in progress while mu is held, so none uses conn's
// file descriptor after it's closed and reused.
func (n *Namespace) startHelper() error {
	started := make(chan error, 1)

	go func() {
		runtime.LockOSThread()

		if err := n.helper.Start(); err != nil {
			started <- err
			return
		}

		started <- nil

		_ = n.helper.Wait()

		close(n.done)
		n.mu.Lock()
		n.conn.Close()
		n.mu.Unlock()

		select {}
	}()

	return <-started
}

// waitReady waits for the helper to say whether it set up the network, which it does before it
// serves anything, and returns why not if it didn't.
func (n *Namespace) waitReady() error {
	var ready response
	if _, err := seqpacket.Receive(int(n.conn.Fd()), &ready); err != nil {
		return fmt.Errorf("the helper exited while it set up the namespace: %w", err)
	}

	if ready.Error != "" {
		return errors.New(ready.Error)
	}

	return nil
}

// PID is the helper's pid.
func (n *Namespace) PID() int {
	return n.helper.Process.Pid
}

// Tap takes the namespace's TAP device. It can be taken once.
func (n *Namespace) Tap() (*os.File, error) {
	files, _, err := n.call(request{Op: opTap})
	if err != nil {
		return nil, err
	}

	if len(files) != 1 {
		seqpacket.CloseFiles(files)
		return nil, errors.New("no TAP device passed back")
	}

	return files[0], nil
}

// Process is a command running inside the namespace.
type Process struct {
	// PID is the command's pid inside the namespace.
	PID int

	// n is the namespace the command runs in.
	n *Namespace

	// status is the socket the helper writes the command's exit to.
	status *os.File
}

// Exec starts `command` inside the namespace, with `env`, in `dir`, on the files `stdio`: its
// stdin, stdout and stderr.
func (n *Namespace) Exec(command, env []string, dir string, stdio [3]*os.File) (*Process, error) {
	fds, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_SEQPACKET|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}

	status := os.NewFile(uintptr(fds[0]), "exit")

	remote := os.NewFile(uintptr(fds[1]), "exit")
	defer remote.Close()

	_, result, err := n.call(request{Op: opExec, Command: command, Env: env, Dir: dir},
		stdio[0], stdio[1], stdio[2], remote)
	if err != nil {
		status.Close()
		return nil, err
	}

	return &Process{PID: result.PID, n: n, status: status}, nil
}

// Wait waits for the process to exit, and returns its exit code: 128 plus the signal if one ended
// it, and 137 if the namespace ended first.
func (p *Process) Wait() int {
	defer p.status.Close()

	var e exit
	if _, err := seqpacket.Receive(int(p.status.Fd()), &e); err != nil {
		return api.SignalExit(unix.SIGKILL)
	}

	return e.Code
}

// Signal sends `sig` to the process's process group.
func (p *Process) Signal(sig unix.Signal) error {
	_, _, err := p.n.call(request{Op: opSignal, PID: p.PID, Signal: int(sig)})
	return err
}

// Dial connects to 127.0.0.1:port inside the namespace, or to [::1]:port if that fails. The helper
// only opens the socket, so a port that's slow to accept holds up no other call.
func (n *Namespace) Dial(port uint16) (net.Conn, error) {
	conn, err := n.dialAddress(netip.AddrPortFrom(api.Localhost, port))
	if err != nil {
		conn, err = n.dialAddress(netip.AddrPortFrom(netip.IPv6Loopback(), port))
	}

	return conn, err
}

// dialAddress connects to `address` inside the namespace, on a socket the helper opens there.
func (n *Namespace) dialAddress(address netip.AddrPort) (net.Conn, error) {
	files, _, err := n.call(request{Op: opSocket, IPv6: address.Addr().Is6()})
	if err != nil {
		return nil, err
	}
	defer seqpacket.CloseFiles(files)

	if len(files) != 1 {
		return nil, errors.New("no socket passed back")
	}

	return connect(files[0], address, dialTimeout)
}

// Listen listens on address inside the namespace.
func (n *Namespace) Listen(address string) (net.Listener, error) {
	files, _, err := n.call(request{Op: opListen, Address: address})
	if err != nil {
		return nil, err
	}
	defer seqpacket.CloseFiles(files)

	if len(files) != 1 {
		return nil, errors.New("no listener passed back")
	}

	return net.FileListener(files[0])
}

// Listeners lists the listening TCP sockets inside the namespace.
func (n *Namespace) Listeners() ([]sockdiag.Listener, error) {
	_, result, err := n.call(request{Op: opListeners})
	if err != nil {
		return nil, err
	}

	var listeners []sockdiag.Listener

	for _, l := range result.Listeners {
		address, err := netip.ParseAddr(l.Address)
		if err != nil {
			return nil, err
		}

		listeners = append(listeners, sockdiag.Listener{Address: address, Port: l.Port})
	}

	return listeners, nil
}

// SetLocalhostFallback turns the localhost fallback on or off.
func (n *Namespace) SetLocalhostFallback(enable bool) error {
	_, _, err := n.call(request{Op: opFallback, Enable: enable})
	return err
}

// closeTimeout is how long Close waits for the helper to end the namespace before it kills it.
const closeTimeout = 10 * time.Second

// Close ends the namespace and everything in it: the helper kills every process started inside,
// then exits.
func (n *Namespace) Close() {
	_ = n.helper.Process.Signal(unix.SIGTERM)

	select {
	case <-n.done:
	case <-time.After(closeTimeout):
		_ = n.helper.Process.Kill()
		<-n.done
	}
}

// Done is closed when the helper, and with it everything in the namespace, has exited.
func (n *Namespace) Done() <-chan struct{} {
	return n.done
}

// call sends the helper the request `r` with `files`, and returns the files and response it sends
// back, or the helper's error.
func (n *Namespace) call(r request, files ...*os.File) ([]*os.File, response, error) {
	n.mu.Lock()
	defer n.mu.Unlock()

	select {
	case <-n.done:
		return nil, response{}, errors.New("the namespace has exited")
	default:
	}

	if err := seqpacket.Send(int(n.conn.Fd()), r, files...); err != nil {
		return nil, response{}, err
	}

	var result response

	passed, err := seqpacket.Receive(int(n.conn.Fd()), &result)
	if err != nil {
		return nil, response{}, err
	}

	if result.Error != "" {
		seqpacket.CloseFiles(passed)
		return nil, response{}, &helperError{message: result.Error, errno: result.Errno}
	}

	return passed, result, nil
}

// connect connects a copy of `socket`, an unconnected TCP socket, to `address`, waiting up to
// `timeout`. The copy is non-blocking, so that the runtime's poller waits for it, and it connects
// on the first call of Write's function, as Write forgets what was writable before it starts.
func connect(socket *os.File, address netip.AddrPort, timeout time.Duration) (net.Conn, error) {
	fd, err := unix.FcntlInt(socket.Fd(), unix.F_DUPFD_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}

	if err := unix.SetNonblock(fd, true); err != nil {
		unix.Close(fd)
		return nil, err
	}

	file := os.NewFile(uintptr(fd), "socket")
	defer file.Close()

	var sockaddr unix.Sockaddr
	if address.Addr().Is4() {
		sockaddr = &unix.SockaddrInet4{Port: int(address.Port()), Addr: address.Addr().As4()}
	} else {
		sockaddr = &unix.SockaddrInet6{Port: int(address.Port()), Addr: address.Addr().As16()}
	}

	if err := file.SetWriteDeadline(time.Now().Add(timeout)); err != nil {
		return nil, err
	}

	raw, err := file.SyscallConn()
	if err != nil {
		return nil, err
	}

	var (
		started    bool
		connectErr error
	)

	err = raw.Write(func(fd uintptr) bool {
		if !started {
			started = true
			connectErr = unix.Connect(int(fd), sockaddr)

			return !errors.Is(connectErr, unix.EINPROGRESS)
		}

		connectErr = nil

		code, err := unix.GetsockoptInt(int(fd), unix.SOL_SOCKET, unix.SO_ERROR)
		if err != nil {
			connectErr = err
			return true
		}

		if code != 0 {
			connectErr = unix.Errno(code)
			return true
		}

		_, err = unix.Getpeername(int(fd))

		return !errors.Is(err, unix.ENOTCONN)
	})
	if err == nil {
		err = connectErr
	}

	if err != nil {
		return nil, fmt.Errorf("dial %s: %w", address, err)
	}

	return net.FileConn(file)
}

// helperError is an error the helper reported, which wraps its errno if it has one.
type helperError struct {
	// message is the helper's error.
	message string

	// errno is the errno behind it, or 0.
	errno unix.Errno
}

// Error is the helper's error message.
func (e *helperError) Error() string { return e.message }

// Unwrap is the errno behind the error, if there is one.
func (e *helperError) Unwrap() error {
	if e.errno == 0 {
		return nil
	}

	return e.errno
}
