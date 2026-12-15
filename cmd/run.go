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

var runFlags struct {
	name           string
	publish        []string
	mirror         []uint
	mirrorAll      bool
	docker         bool
	dockerAddress  string
	dockerUpstream string
	subnet         string
	mtu            int
}

var runCmd = &cobra.Command{
	Use:   "run [flags] -- command [args...]",
	Short: "Run a command in its own network namespace",
	Long: `Run a command in its own network namespace, and exit with its exit code.

The command gets a private localhost and reaches the internet through a user-space TCP/IP stack.
The host's own localhost is at the namespace's gateway address. Nothing reaches the command from
outside unless it's published (--publish, or the publish command while it runs), and the command
reaches the host's ports on localhost only where they're mirrored (--mirror).

While it runs, the namespace serves its API on a socket named after --name, which the ports,
publish, unpublish and status commands use.`,
	Example: `  # serve a dev server on the host's port 32000
  network-namespace run --name preview-1 --publish 32000:3000 -- npm run dev

  # keep the host's build cache reachable at localhost:12321, and give containers their own ports
  network-namespace run --name phone-2 --mirror 12321 --docker --docker-address 198.18.0.2 -- ./boot.sh`,
	Args: cobra.MinimumNArgs(1),
	RunE: run,
}

func init() {
	flags := runCmd.Flags()
	flags.StringVar(&runFlags.name, "name", "", "name for the namespace's API socket (default: the process id)")
	flags.StringArrayVarP(&runFlags.publish, "publish", "p", nil,
		"publish a port inside on the host, as [[host_address:]host_port:]port; repeatable")
	flags.UintSliceVar(&runFlags.mirror, "mirror", nil, "a host port to reach at the same port on localhost inside; repeatable")
	flags.BoolVar(&runFlags.mirrorAll, "mirror-all", false, "mirror every host port listening on loopback or a wildcard address")
	flags.BoolVar(&runFlags.docker, "docker", false, "serve DOCKER_HOST inside, publishing containers' ports on --docker-address")
	flags.StringVar(&runFlags.dockerAddress, "docker-address", "", "the namespace's own host address for containers' ports, with --docker")
	flags.StringVar(&runFlags.dockerUpstream, "docker-upstream", "127.0.0.1:2375", "the Docker daemon, with --docker")
	flags.StringVar(&runFlags.subnet, "subnet", "192.168.127.0/24", "the subnet between the namespace and its gateway")
	flags.IntVar(&runFlags.mtu, "mtu", 65520, "the namespace's MTU")
	flags.SetInterspersed(false)
	rootCmd.AddCommand(runCmd)
}

type publishSpec struct {
	hostAddress string
	hostPort    uint16
	port        uint16
}

func parsePublish(spec string) (publishSpec, error) {
	parts := strings.Split(spec, ":")
	var p publishSpec
	var err error
	parse := func(s string) uint16 {
		n, e := strconv.ParseUint(s, 10, 16)
		if e != nil && err == nil {
			err = fmt.Errorf("bad port %q in %q", s, spec)
		}
		return uint16(n)
	}
	switch len(parts) {
	case 1:
		p.port = parse(parts[0])
		p.hostPort = p.port
	case 2:
		p.hostPort, p.port = parse(parts[0]), parse(parts[1])
	case 3:
		p.hostAddress, p.hostPort, p.port = parts[0], parse(parts[1]), parse(parts[2])
	default:
		return p, fmt.Errorf("bad publication %q: want [[host_address:]host_port:]port", spec)
	}
	return p, err
}

func run(cmd *cobra.Command, args []string) error {
	log.SetFlags(0)
	log.SetPrefix("network-namespace: ")

	subnet, err := netip.ParsePrefix(runFlags.subnet)
	if err != nil || !subnet.Addr().Is4() || subnet.Bits() > 30 {
		return fmt.Errorf("bad --subnet %q: want an IPv4 subnet of at least 4 addresses", runFlags.subnet)
	}
	subnet = subnet.Masked()
	gateway := subnet.Addr().Next()
	address := gateway.Next()

	var publications []publishSpec
	for _, spec := range runFlags.publish {
		p, err := parsePublish(spec)
		if err != nil {
			return err
		}
		publications = append(publications, p)
	}

	var dockerAddress netip.Addr
	if runFlags.docker {
		if dockerAddress, err = netip.ParseAddr(runFlags.dockerAddress); err != nil {
			return fmt.Errorf("--docker needs --docker-address, the namespace's own address on the host: %v", err)
		}
	}

	name := runFlags.name
	if name == "" {
		name = strconv.Itoa(os.Getpid())
	}

	dir, _ := os.Getwd()
	ns, err := namespace.Start(namespace.Options{
		Command: args,
		Dir:     dir,
		Address: netip.PrefixFrom(address, subnet.Bits()),
		Gateway: gateway,
		MTU:     runFlags.mtu,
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
		return fail(fmt.Errorf("take the TAP device: %w", err))
	}
	stack, err := netstack.Start(tap, netstack.Config{
		Gateway: netip.PrefixFrom(gateway, subnet.Bits()),
		MTU:     uint32(runFlags.mtu),
	})
	if err != nil {
		return fail(fmt.Errorf("start the network stack: %w", err))
	}
	defer stack.Close()

	publisher := forward.NewPublisher(ns)
	for _, p := range publications {
		if _, err := publisher.Publish(p.hostAddress, p.hostPort, p.port); err != nil {
			return fail(fmt.Errorf("publish %d: %w", p.port, err))
		}
	}

	inwards := forward.NewInwards(ns)
	env := commandEnv(name, gateway)

	if runFlags.docker {
		listener, err := ns.Listen("127.0.0.1:2375")
		if err != nil {
			return fail(fmt.Errorf("listen for Docker inside: %w", err))
		}
		proxy := &dockerproxy.Proxy{Address: dockerAddress, Upstream: runFlags.dockerUpstream, Forwarder: inwards}
		go func() { log.Printf("docker proxy: %v", proxy.Serve(listener)) }()
		env = setEnv(env, "DOCKER_HOST", "tcp://127.0.0.1:2375")
	}

	stop := make(chan struct{})
	defer close(stop)
	if runFlags.mirrorAll || len(runFlags.mirror) > 0 {
		mirror := &forward.Mirror{All: runFlags.mirrorAll, Ports: map[uint16]bool{}, Proc: "/proc/self/net"}
		for _, port := range runFlags.mirror {
			if port == 0 || port > 65535 {
				return fail(fmt.Errorf("bad --mirror port %d", port))
			}
			mirror.Ports[uint16(port)] = true
		}
		mirror.Exclude = func() map[uint16]bool {
			excluded := publisher.HostPorts()
			if runFlags.docker {
				if _, port, err := net.SplitHostPort(runFlags.dockerUpstream); err == nil {
					n, _ := strconv.ParseUint(port, 10, 16)
					excluded[uint16(n)] = true
				}
			}
			return excluded
		}
		// Mirror once before the command starts, so the ports are there from its first moment.
		mirror.Sync(inwards)
		go mirror.Run(inwards, stop)
	}

	closeAPI, err := control.Serve(control.SocketPath(name), &backend{
		name: name, ns: ns, address: address, publisher: publisher, inwards: inwards,
	})
	if err != nil {
		return fail(err)
	}
	defer closeAPI()

	if err := ns.Run(env); err != nil {
		return fail(fmt.Errorf("start %s: %w", args[0], err))
	}

	signals := make(chan os.Signal, 4)
	signal.Notify(signals, syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP, syscall.SIGQUIT)
	for {
		select {
		case sig := <-signals:
			_ = ns.Signal(sig)
		case <-ns.Done():
			closeAPI()
			os.Exit(ns.ExitCode())
		}
	}
}

// commandEnv is the command's environment: the caller's, naming the namespace, with a DOCKER_HOST
// on the host's loopback moved to the gateway, where the host's loopback is.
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

func setEnv(env []string, key, value string) []string {
	var result []string
	for _, kv := range env {
		if !strings.HasPrefix(kv, key+"=") {
			result = append(result, kv)
		}
	}
	return append(result, key+"="+value)
}

type backend struct {
	name      string
	ns        *namespace.Namespace
	address   netip.Addr
	publisher *forward.Publisher
	inwards   *forward.Inwards
}

func (b *backend) Status() control.Status {
	return control.Status{
		Name:         b.name,
		Pid:          b.ns.Pid(),
		Address:      b.address.String(),
		Publications: b.publisher.Publications(),
		Forwards:     b.inwards.Forwards(),
	}
}

func (b *backend) Ports() ([]uint16, error) {
	listeners, err := b.ns.Listeners()
	if err != nil {
		return nil, err
	}
	// Leave out what this process listens on inside: mirrors and container forwards.
	ours := map[uint16]bool{}
	for _, f := range b.inwards.Forwards() {
		ours[f.Port] = true
	}
	if runFlags.docker {
		ours[2375] = true
	}
	var mine []procnet.Listener
	for _, l := range listeners {
		if !ours[l.Port] {
			mine = append(mine, l)
		}
	}
	return procnet.Ports(mine), nil
}

func (b *backend) Publish(request control.PublishRequest) (forward.Publication, error) {
	if request.Port == 0 {
		return forward.Publication{}, errors.New("no port to publish")
	}
	return b.publisher.Publish(request.HostAddress, request.HostPort, request.Port)
}

func (b *backend) Unpublish(hostPort uint16) error {
	return b.publisher.Unpublish(hostPort)
}
