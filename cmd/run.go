package cmd

import (
	"errors"
	"fmt"
	"log"
	"net"
	"net/netip"
	"net/url"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"

	"github.com/spf13/cobra"

	"github.com/orianna-ai/network-namespace/internal/control"
	"github.com/orianna-ai/network-namespace/internal/dockerproxy"
	"github.com/orianna-ai/network-namespace/internal/forward"
	"github.com/orianna-ai/network-namespace/internal/namespace"
	"github.com/orianna-ai/network-namespace/internal/netstack"
	"github.com/orianna-ai/network-namespace/internal/procnet"
)

var (
	runName           string
	runForwards       []string
	runReverses       []string
	runReverseAll     bool
	runDocker         bool
	runDockerAddress  string
	runDockerUpstream string
	runSubnet         string
	runMTU            int
)

var runCmd = &cobra.Command{
	Use:   "run [--name NAME] [--forward SPEC...] [--reverse SPEC...] -- COMMAND [ARG...]",
	Short: "Run a command in its own network namespace",
	Long:  "Run a command in its own network namespace, and exit with its exit status. The command gets a private localhost, reaches the internet through a user-space TCP/IP stack, and reaches the host's localhost at the namespace's gateway address. Nothing outside reaches the command except through a forward, and the command reaches a host port on its own localhost only through a reverse. While it runs, the namespace serves the port and status commands under --name.",
	Example: `  # two dev servers on port 3000, on host ports 32001 and 32002
  network-namespace run --name a --forward 32001:3000 -- npm run dev
  network-namespace run --name b --forward 32002:3000 -- npm run dev

  # keep the build cache at localhost:12321, and give containers their own ports
  network-namespace run --name c --reverse 12321 --docker --docker-address 198.18.0.2 -- ./boot.sh`,
	Args: cobra.MinimumNArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		return runNamespace(args)
	},
}

func init() {
	rootCmd.AddCommand(runCmd)

	flags := runCmd.Flags()
	flags.SetInterspersed(false)
	flags.StringVar(&runName, "name", "", "name to serve port and status under (default: the process id)")
	flags.StringArrayVar(&runForwards, "forward", nil, "carry a host port to a port inside, as [[host_address:]host_port:]port, repeated for each one")
	flags.StringArrayVar(&runReverses, "reverse", nil, "carry a port inside to a host port, as port[:host_port], repeated for each one")
	flags.BoolVar(&runReverseAll, "reverse-all", false, "keep every port the host listens on reachable at the same port inside")
	flags.BoolVar(&runDocker, "docker", false, "serve DOCKER_HOST inside, publishing containers' ports on --docker-address and reversing them")
	flags.StringVar(&runDockerAddress, "docker-address", "", "the namespace's own host address for its containers' ports, with --docker")
	flags.StringVar(&runDockerUpstream, "docker-upstream", "127.0.0.1:2375", "the Docker daemon, with --docker")
	flags.StringVar(&runSubnet, "subnet", "192.168.127.0/24", "the subnet between the namespace and its gateway")
	flags.IntVar(&runMTU, "mtu", 65520, "the namespace's MTU")
}

// runNamespace runs `args` in a new namespace and returns its exit status as an exitError.
func runNamespace(args []string) error {
	log.SetFlags(0)
	log.SetPrefix("network-namespace: ")

	subnet, err := netip.ParsePrefix(runSubnet)
	if err != nil || !subnet.Addr().Is4() || subnet.Bits() > 30 {
		return fmt.Errorf("%q isn't an IPv4 subnet of at least 4 addresses", runSubnet)
	}

	subnet = subnet.Masked()
	gateway := subnet.Addr().Next()
	address := gateway.Next()

	var forwards []forwardSpec

	for _, spec := range runForwards {
		f, err := parseForward(spec)
		if err != nil {
			return err
		}

		forwards = append(forwards, f)
	}

	var reverses []reverseSpec

	for _, spec := range runReverses {
		r, err := parseReverse(spec)
		if err != nil {
			return err
		}

		reverses = append(reverses, r)
	}

	var dockerAddress netip.Addr
	if runDocker {
		if dockerAddress, err = netip.ParseAddr(runDockerAddress); err != nil {
			return fmt.Errorf("--docker needs --docker-address, the namespace's own address on the host: %w", err)
		}
	}

	name := runName
	if name == "" {
		name = strconv.Itoa(os.Getpid())
	}

	dir, err := os.Getwd()
	if err != nil {
		return err
	}

	ns, err := namespace.Start(namespace.Options{
		Command: args,
		Dir:     dir,
		Address: netip.PrefixFrom(address, subnet.Bits()),
		Gateway: gateway,
		MTU:     runMTU,
	})
	if err != nil {
		return err
	}

	fail := func(err error) error {
		_ = ns.Signal(syscall.SIGKILL)
		<-ns.Done()

		return err
	}

	tap, err := ns.Tap()
	if err != nil {
		return fail(fmt.Errorf("failed to take the TAP device: %w", err))
	}

	stack, err := netstack.Start(tap, netstack.Config{Gateway: netip.PrefixFrom(gateway, subnet.Bits()), MTU: uint32(runMTU)})
	if err != nil {
		return fail(fmt.Errorf("failed to start the network stack: %w", err))
	}
	defer stack.Close()

	b := &backend{
		name:     name,
		ns:       ns,
		address:  address,
		forwards: forward.NewForwards(ns),
		reverses: forward.NewReverses(ns),
	}

	for _, f := range forwards {
		if _, err := b.AddForward(control.ForwardRequest{HostAddress: f.hostAddress, HostPort: f.hostPort, Port: f.port}); err != nil {
			return fail(fmt.Errorf("failed to forward host port %d: %w", f.hostPort, err))
		}
	}

	for _, r := range reverses {
		if _, err := b.AddReverse(control.ReverseRequest{Port: r.port, HostPort: r.hostPort}); err != nil {
			return fail(fmt.Errorf("failed to reverse port %d: %w", r.port, err))
		}
	}

	env := commandEnv(name, gateway)

	if runDocker {
		listener, err := ns.Listen("127.0.0.1:2375")
		if err != nil {
			return fail(fmt.Errorf("failed to listen for Docker inside: %w", err))
		}

		b.docker = true
		proxy := &dockerproxy.Proxy{Address: dockerAddress, Upstream: runDockerUpstream, Reverses: b.reverses}

		go func() { log.Printf("docker proxy: %v", proxy.Serve(listener)) }()

		env = setEnv(env, "DOCKER_HOST", "tcp://127.0.0.1:2375")
	}

	stop := make(chan struct{})
	defer close(stop)

	if runReverseAll {
		auto := &forward.Auto{Proc: "/proc/self/net", Exclude: b.excluded}

		// Reverse once before the command starts, so the ports are there from its first moment.
		auto.Sync(b.reverses)

		go auto.Run(b.reverses, stop)
	}

	closeAPI, err := control.Serve(control.SocketPath(name), b)
	if err != nil {
		return fail(err)
	}
	defer closeAPI()

	if err := ns.Run(env); err != nil {
		return fail(fmt.Errorf("failed to start %s: %w", args[0], err))
	}

	signals := make(chan os.Signal, 4)
	signal.Notify(signals, syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP, syscall.SIGQUIT)

	for {
		select {
		case sig := <-signals:
			_ = ns.Signal(sig)
		case <-ns.Done():
			return &exitError{code: ns.ExitCode()}
		}
	}
}

// commandEnv is the command's environment: the caller's, naming the namespace, with a DOCKER_HOST
// on the host's loopback moved to `gateway`, where the host's loopback is.
func commandEnv(name string, gateway netip.Addr) []string {
	env := setEnv(os.Environ(), "NETWORK_NAMESPACE", name)

	if dockerHost, ok := os.LookupEnv("DOCKER_HOST"); ok {
		if u, err := url.Parse(dockerHost); err == nil && u.Scheme == "tcp" {
			if ip, err := netip.ParseAddr(u.Hostname()); (err == nil && ip.IsLoopback()) || u.Hostname() == "localhost" {
				u.Host = net.JoinHostPort(gateway.String(), u.Port())
				env = setEnv(env, "DOCKER_HOST", u.String())
			}
		}
	}

	return env
}

// setEnv sets `key` to `value` in `env`.
func setEnv(env []string, key string, value string) []string {
	var result []string

	for _, kv := range env {
		if !strings.HasPrefix(kv, key+"=") {
			result = append(result, kv)
		}
	}

	return append(result, key+"="+value)
}

// backend serves a running namespace's API.
type backend struct {
	name     string
	ns       *namespace.Namespace
	address  netip.Addr
	forwards *forward.Forwards
	reverses *forward.Reverses
	docker   bool
}

func (b *backend) Status() control.Status {
	return control.Status{
		Name:     b.name,
		Pid:      b.ns.Pid(),
		Address:  b.address.String(),
		Forwards: b.forwards.List(),
		Reverses: b.reverses.List(),
	}
}

// Ports lists the ports the command listens on inside, leaving out the namespace's own.
func (b *backend) Ports() ([]uint16, error) {
	listeners, err := b.ns.Listeners()
	if err != nil {
		return nil, err
	}

	ours := map[uint16]bool{}
	for _, r := range b.reverses.List() {
		ours[r.Port] = true
	}

	if b.docker {
		ours[2375] = true
	}

	var theirs []procnet.Listener

	for _, l := range listeners {
		if !ours[l.Port] {
			theirs = append(theirs, l)
		}
	}

	return procnet.Ports(theirs), nil
}

func (b *backend) AddForward(request control.ForwardRequest) (forward.Forward, error) {
	if request.Port == 0 {
		return forward.Forward{}, errors.New("no port to forward to")
	}

	return b.forwards.Add(request.HostAddress, request.HostPort, request.Port)
}

func (b *backend) RemoveForward(hostPort uint16) error {
	return b.forwards.Remove(hostPort)
}

func (b *backend) AddReverse(request control.ReverseRequest) (forward.Reverse, error) {
	if request.Port == 0 || request.HostPort == 0 {
		return forward.Reverse{}, errors.New("a reverse needs a port and a host port")
	}

	target := netip.AddrPortFrom(netip.AddrFrom4([4]byte{127, 0, 0, 1}), request.HostPort)

	return b.reverses.Add(request.Port, target, forward.OwnerUser)
}

func (b *backend) RemoveReverse(port uint16) error {
	return b.reverses.Remove(port, "")
}

// excluded are the host ports --reverse-all leaves alone: the namespace's own forwards, and the
// Docker daemon, which --docker serves inside instead.
func (b *backend) excluded() map[uint16]bool {
	excluded := b.forwards.HostPorts()

	if b.docker {
		if _, port, err := net.SplitHostPort(runDockerUpstream); err == nil {
			if n, err := strconv.ParseUint(port, 10, 16); err == nil {
				excluded[uint16(n)] = true
			}
		}
	}

	return excluded
}
