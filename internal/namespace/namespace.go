// Package namespace runs a command in its own network namespace. The calling process, the
// supervisor, stays in its own namespaces; a helper it starts in the new ones sets up the network,
// starts the command, and opens sockets inside the namespace for the supervisor on request. A
// multithreaded Go process can't enter a user namespace itself, so this is how the supervisor
// reaches inside.
package namespace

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

	"github.com/orianna-ai/network-namespace/internal/procnet"
)

// Options configure a namespace.
type Options struct {
	// Command is the command to run inside, and Dir its working directory.
	Command []string
	Dir     string

	// Address is the namespace's address on its TAP device, Gateway the address it routes
	// through, and MTU the device's MTU.
	Address netip.Prefix
	Gateway netip.Addr
	MTU     int

	// Fallback, when valid, is where connections to 127.0.0.1 inside go when nothing inside listens
	// on their port: an address on the gateway's side of the link, where the supervisor decides.
	Fallback netip.Addr
}

// Namespace is a running namespace.
type Namespace struct {
	helper *exec.Cmd
	conn   *os.File
	mu     sync.Mutex
	done   chan struct{}
	code   int
}

// Start starts the helper in new namespaces. The command doesn't run until Run.
func Start(options Options) (*Namespace, error) {
	if len(options.Command) == 0 {
		return nil, errors.New("no command")
	}

	config, err := json.Marshal(helperConfig{
		Command:  options.Command,
		Dir:      options.Dir,
		Address:  options.Address,
		Gateway:  options.Gateway,
		MTU:      options.MTU,
		TapName:  "tap0",
		Fallback: options.Fallback,
	})
	if err != nil {
		return nil, err
	}

	fds, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_SEQPACKET|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	conn := os.NewFile(uintptr(fds[0]), "supervisor")
	child := os.NewFile(uintptr(fds[1]), "helper")
	defer child.Close()

	self, err := os.Executable()
	if err != nil {
		conn.Close()
		return nil, err
	}

	helper := exec.Command(self, HelperCommand, string(config))
	helper.Stdin, helper.Stdout, helper.Stderr = os.Stdin, os.Stdout, os.Stderr
	helper.ExtraFiles = []*os.File{child}
	helper.SysProcAttr = &syscall.SysProcAttr{
		Cloneflags: unix.CLONE_NEWUSER | unix.CLONE_NEWNET | unix.CLONE_NEWPID |
			unix.CLONE_NEWIPC | unix.CLONE_NEWUTS,
		UidMappings:                []syscall.SysProcIDMap{{ContainerID: os.Getuid(), HostID: os.Getuid(), Size: 1}},
		GidMappings:                []syscall.SysProcIDMap{{ContainerID: os.Getgid(), HostID: os.Getgid(), Size: 1}},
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

		err := helper.Wait()
		n.code = exitCode(helper, err)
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
	file, _, err := n.call(request{Op: opTap})
	if err == nil && file == nil {
		err = errors.New("no TAP device passed back")
	}
	return file, err
}

// Run starts the command with env.
func (n *Namespace) Run(env []string) error {
	_, _, err := n.call(request{Op: opStart, Env: env})
	return err
}

// Dial connects to 127.0.0.1:port inside the namespace, or to [::1]:port if nothing listens there.
func (n *Namespace) Dial(port uint16) (net.Conn, error) {
	file, _, err := n.call(request{Op: opDial, Port: port})
	if err != nil {
		return nil, err
	}
	defer file.Close()
	return net.FileConn(file)
}

// Listen listens on address inside the namespace.
func (n *Namespace) Listen(address string) (net.Listener, error) {
	file, _, err := n.call(request{Op: opListen, Address: address})
	if err != nil {
		return nil, err
	}
	defer file.Close()
	return net.FileListener(file)
}

// Listeners lists the listening TCP sockets inside the namespace.
func (n *Namespace) Listeners() ([]procnet.Listener, error) {
	_, result, err := n.call(request{Op: opListeners})
	if err != nil {
		return nil, err
	}
	var listeners []procnet.Listener
	for _, l := range result.Listeners {
		address, err := netip.ParseAddr(l.Address)
		if err != nil {
			return nil, err
		}
		listeners = append(listeners, procnet.Listener{Address: address, Port: l.Port})
	}
	return listeners, nil
}

// Signal sends sig to the helper, which passes it on to the command.
func (n *Namespace) Signal(sig os.Signal) error {
	return n.helper.Process.Signal(sig)
}

// Done is closed when the helper, and with it everything in the namespace, has exited.
func (n *Namespace) Done() <-chan struct{} {
	return n.done
}

// ExitCode is the command's exit code, once Done is closed.
func (n *Namespace) ExitCode() int {
	<-n.done
	return n.code
}

func (n *Namespace) call(r request) (*os.File, response, error) {
	n.mu.Lock()
	defer n.mu.Unlock()

	select {
	case <-n.done:
		return nil, response{}, errors.New("the namespace has exited")
	default:
	}

	if err := send(int(n.conn.Fd()), r, nil); err != nil {
		return nil, response{}, err
	}
	var result response
	file, err := receive(int(n.conn.Fd()), &result)
	if err != nil {
		return nil, response{}, err
	}
	if result.Error != "" {
		if file != nil {
			file.Close()
		}
		return nil, response{}, errors.New(result.Error)
	}
	return file, result, nil
}

func exitCode(cmd *exec.Cmd, err error) int {
	if err == nil {
		return 0
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		if status, ok := exit.Sys().(syscall.WaitStatus); ok && status.Signaled() {
			return 128 + int(status.Signal())
		}
		return exit.ExitCode()
	}
	return 125
}
