// Package netns runs network namespaces. The calling process, the daemon, stays in its own
// namespaces; a helper it starts as pid 1 of new ones sets up the network, runs commands, and opens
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

	"golang.org/x/sys/unix"

	"github.com/orianna-ai/network-namespace/internal/seqpacket"
	"github.com/orianna-ai/network-namespace/internal/sockdiag"
)

// Options configure a namespace.
type Options struct {
	// Address is the namespace's address on its TAP device, Gateway the address it routes
	// through, and MTU the device's MTU.
	Address netip.Prefix
	Gateway netip.Addr
	MTU     int

	// Fallback is where connections to 127.0.0.1 inside go, while the fallback is on, when nothing
	// inside listens on their port: an address on the gateway's side of the link.
	Fallback netip.Addr

	// Resolvers are the host's DNS resolvers on loopback addresses, which inside are the
	// namespace's own.
	Resolvers []netip.Addr

	// DNS is where DNS queries to Resolvers inside go: an address on the gateway's side of the
	// link.
	DNS netip.Addr
}

// Namespace is a running namespace.
type Namespace struct {
	helper *exec.Cmd
	conn   *os.File
	mu     sync.Mutex
	done   chan struct{}
}

// Start starts the helper in new namespaces.
func Start(options Options) (*Namespace, error) {
	config, err := json.Marshal(helperConfig{
		Address:   options.Address,
		Gateway:   options.Gateway,
		MTU:       options.MTU,
		TapName:   "tap0",
		Fallback:  options.Fallback,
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

	helper := exec.Command(self, HelperCommand, string(config))
	helper.Stdout, helper.Stderr = os.Stderr, os.Stderr
	helper.ExtraFiles = []*os.File{child}
	helper.SysProcAttr = &syscall.SysProcAttr{
		Cloneflags: unix.CLONE_NEWUSER | unix.CLONE_NEWNET | unix.CLONE_NEWPID |
			unix.CLONE_NEWIPC | unix.CLONE_NEWUTS,
		UidMappings: []syscall.SysProcIDMap{
			{ContainerID: os.Getuid(), HostID: os.Getuid(), Size: 1},
		},
		GidMappings: []syscall.SysProcIDMap{
			{ContainerID: os.Getgid(), HostID: os.Getgid(), Size: 1},
		},
		GidMappingsEnableSetgroups: false,
		AmbientCaps:                []uintptr{unix.CAP_NET_ADMIN},
		Pdeathsig:                  unix.SIGKILL,
	}

	// Pdeathsig fires when the thread that started the helper exits, not the process, so start it
	// from a thread that never exits.
	started := make(chan error, 1)
	n := &Namespace{helper: helper, conn: conn, done: make(chan struct{})}

	go func() {
		runtime.LockOSThread()

		if err := helper.Start(); err != nil {
			started <- err
			return
		}

		started <- nil

		_ = helper.Wait()

		conn.Close()
		close(n.done)

		select {}
	}()

	if err := <-started; err != nil {
		conn.Close()
		return nil, fmt.Errorf("start the helper: %w", err)
	}

	return n, nil
}

// Pid is the helper's pid in the caller's pid namespace.
func (n *Namespace) Pid() int {
	return n.helper.Process.Pid
}

// Tap takes the namespace's TAP device. It can be taken once.
func (n *Namespace) Tap() (*os.File, error) {
	files, _, err := n.call(request{Op: opTap})
	if err != nil {
		return nil, err
	}

	if len(files) != 1 {
		seqpacket.Close(files)
		return nil, errors.New("no TAP device passed back")
	}

	return files[0], nil
}

// Process is a command running inside the namespace.
type Process struct {
	// Pid is the command's pid inside the namespace.
	Pid int

	n      *Namespace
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

	return &Process{Pid: result.Pid, n: n, status: status}, nil
}

// Wait waits for the process to exit, and returns its exit code: 128 plus the signal if one ended
// it, and 137 if the namespace ended first.
func (p *Process) Wait() int {
	defer p.status.Close()

	var e exit
	if _, err := seqpacket.Receive(int(p.status.Fd()), &e); err != nil {
		return 128 + int(unix.SIGKILL)
	}

	return e.Code
}

// Signal sends `sig` to the process's process group.
func (p *Process) Signal(sig syscall.Signal) error {
	_, _, err := p.n.call(request{Op: opSignal, Pid: p.Pid, Signal: int(sig)})
	return err
}

// Dial connects to 127.0.0.1:port inside the namespace, or to [::1]:port if nothing listens there.
func (n *Namespace) Dial(port uint16) (net.Conn, error) {
	files, _, err := n.call(request{Op: opDial, Port: port})
	if err != nil {
		return nil, err
	}
	defer seqpacket.Close(files)

	if len(files) != 1 {
		return nil, errors.New("no connection passed back")
	}

	return net.FileConn(files[0])
}

// Listen listens on address inside the namespace.
func (n *Namespace) Listen(address string) (net.Listener, error) {
	files, _, err := n.call(request{Op: opListen, Address: address})
	if err != nil {
		return nil, err
	}
	defer seqpacket.Close(files)

	if len(files) != 1 {
		return nil, errors.New("no listener passed back")
	}

	return net.FileListener(files[0])
}

// Listeners lists the listening TCP sockets inside the namespace.
func (n *Namespace) Listeners() ([]sockdiag.Socket, error) {
	_, result, err := n.call(request{Op: opListeners})
	if err != nil {
		return nil, err
	}

	var listeners []sockdiag.Socket

	for _, l := range result.Listeners {
		address, err := netip.ParseAddr(l.Address)
		if err != nil {
			return nil, err
		}

		listeners = append(listeners, sockdiag.Socket{Address: address, Port: l.Port})
	}

	return listeners, nil
}

// SetFallback turns the localhost fallback on or off.
func (n *Namespace) SetFallback(enable bool) error {
	_, _, err := n.call(request{Op: opFallback, Enable: enable})
	return err
}

// Close ends the namespace and everything in it.
func (n *Namespace) Close() {
	_ = n.helper.Process.Kill()
	<-n.done
}

// Done is closed when the helper, and with it everything in the namespace, has exited.
func (n *Namespace) Done() <-chan struct{} {
	return n.done
}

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
		seqpacket.Close(passed)
		return nil, response{}, &helperError{message: result.Error, errno: result.Errno}
	}

	return passed, result, nil
}

// helperError is an error the helper reported, which wraps its errno if it has one.
type helperError struct {
	// message is the helper's error.
	message string

	// errno is the errno behind it, or 0.
	errno syscall.Errno
}

func (e *helperError) Error() string { return e.message }

func (e *helperError) Unwrap() error {
	if e.errno == 0 {
		return nil
	}

	return e.errno
}
