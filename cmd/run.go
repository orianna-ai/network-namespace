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
	"sync"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"github.com/orianna-ai/network-namespace/internal/control"
	"github.com/orianna-ai/network-namespace/internal/dockerproxy"
	"github.com/orianna-ai/network-namespace/internal/egress"
	"github.com/orianna-ai/network-namespace/internal/forward"
	"github.com/orianna-ai/network-namespace/internal/namespace"
	"github.com/orianna-ai/network-namespace/internal/netstack"
	"github.com/orianna-ai/network-namespace/internal/procnet"
)

var (
	runName           string
	runIngress        []string
	runEgress         []string
	runDocker         bool
	runDockerAddress  string
	runDockerUpstream string
	runSubnet         string
	runMTU            int
)

var runCmd = &cobra.Command{
	Use:   "run [--name NAME] [--ingress RULE...] [--egress internet,host] -- COMMAND [ARG...]",
	Short: "Run a command in its own network namespace",
	Long: `Run a command in its own network namespace, with a private localhost, and exit with its exit status.

Ingress rules carry a host port to a port inside, as [[host_address:]host_port:]port. Nothing else reaches the command.

Egress decides what the command reaches, and is nothing unless allowed:
  internet  public addresses, and the host's DNS resolvers
  host      the host's localhost: a connection to 127.0.0.1 inside reaches the host when nothing inside listens on its port, and the namespace's gateway address always does
Private and link-local addresses, like the pod network and the cloud's metadata server, are never reachable.

While it runs, the namespace serves the ingress and status commands under --name.`,
	Example: `  # two dev servers on port 3000, on host ports 32001 and 32002
  network-namespace run --name a --ingress 32001:3000 --egress internet -- npm run dev
  network-namespace run --name b --ingress 32002:3000 --egress internet -- npm run dev

  # reach the host's database at localhost:5432, and give containers their own ports
  network-namespace run --name c --egress internet,host --docker --docker-address 198.18.0.2 -- ./boot.sh`,
	Args: cobra.MinimumNArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		return runNamespace(args)
	},
}

func init() {
	rootCmd.AddCommand(runCmd)

	flags := runCmd.Flags()
	flags.SetInterspersed(false)
	flags.StringVar(&runName, "name", "", "name to serve ingress and status under (default: the process id)")
	flags.StringArrayVar(&runIngress, "ingress", nil, "carry a host port to a port inside, as [[host_address:]host_port:]port, repeated for each one")
	flags.StringSliceVar(&runEgress, "egress", nil, "what the command may reach: internet, host, or both")
	flags.BoolVar(&runDocker, "docker", false, "serve DOCKER_HOST inside, publishing containers' ports on --docker-address and carrying them in")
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
	if err != nil || !subnet.Addr().Is4() || subnet.Bits() > 29 {
		return fmt.Errorf("%q isn't an IPv4 subnet of at least 8 addresses", runSubnet)
	}

	subnet = subnet.Masked()
	gateway := subnet.Addr().Next()
	address := gateway.Next()
	localhost := address.Next()

	var ingress []control.IngressRequest

	for _, spec := range runIngress {
		request, err := parseIngress(spec)
		if err != nil {
			return err
		}

		ingress = append(ingress, request)
	}

	policy := egress.Policy{Gateway: gateway, Localhost: localhost, Resolvers: egress.Resolvers("/etc/resolv.conf")}

	for _, destination := range runEgress {
		switch destination {
		case egress.Internet:
			policy.Internet = true
		case egress.Host:
			policy.Host = true
		default:
			return fmt.Errorf("--egress %q isn't internet or host", destination)
		}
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

	var fallback netip.Addr
	if policy.Host {
		fallback = localhost
	}

	ns, err := namespace.Start(namespace.Options{
		Command:  args,
		Dir:      dir,
		Address:  netip.PrefixFrom(address, subnet.Bits()),
		Gateway:  gateway,
		MTU:      runMTU,
		Fallback: fallback,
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

	stack, err := netstack.Start(tap, netstack.Config{
		Gateway:   netip.PrefixFrom(gateway, subnet.Bits()),
		Addresses: []netip.Addr{localhost},
		MTU:       uint32(runMTU),
		Dial:      (&dialer{policy: policy, ns: ns}).dial,
	})
	if err != nil {
		return fail(fmt.Errorf("failed to start the network stack: %w", err))
	}
	defer stack.Close()

	b := &backend{
		name:     name,
		ns:       ns,
		address:  address,
		egress:   runEgress,
		forwards: forward.NewForwards(ns),
		reverses: forward.NewReverses(ns),
	}

	for _, request := range ingress {
		if _, err := b.AddIngress(request); err != nil {
			return fail(fmt.Errorf("failed to carry host port %d in: %w", request.HostPort, err))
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

// dialer opens the connections the command opens out of the namespace, as the policy allows.
type dialer struct {
	policy egress.Policy
	ns     *namespace.Namespace
	denied sync.Map
}

func (d *dialer) dial(network string, destination netip.AddrPort) (net.Conn, error) {
	target, err := d.policy.Target(destination)
	if err != nil {
		// Log each refused destination once a minute.
		last, _ := d.denied.Load(destination)
		if last, ok := last.(time.Time); !ok || time.Since(last) > time.Minute {
			d.denied.Store(destination, time.Now())
			log.Printf("refused a connection: %v", err)
		}

		return nil, err
	}

	// A connection to 127.0.0.1 inside comes here when the helper hadn't seen anything listen on
	// its port. Something may have started to since, and comes first.
	if network == "tcp" && destination.Addr() == d.policy.Localhost && d.listeningInside(destination.Port()) {
		return d.ns.Dial(destination.Port())
	}

	return net.DialTimeout(network, target.String(), 10*time.Second)
}

// listeningInside reports whether something listens on `port` at 127.0.0.1 or a wildcard address
// inside the namespace.
func (d *dialer) listeningInside(port uint16) bool {
	listeners, err := d.ns.Listeners()
	if err != nil {
		return false
	}

	for _, l := range listeners {
		if l.Port == port && (l.Address.IsUnspecified() || l.Address == netip.AddrFrom4([4]byte{127, 0, 0, 1})) {
			return true
		}
	}

	return false
}

// backend serves a running namespace's API.
type backend struct {
	name     string
	ns       *namespace.Namespace
	address  netip.Addr
	egress   []string
	forwards *forward.Forwards
	reverses *forward.Reverses
	docker   bool
}

func (b *backend) Status() control.Status {
	return control.Status{
		Name:      b.name,
		Pid:       b.ns.Pid(),
		Address:   b.address.String(),
		Egress:    b.egress,
		Ingress:   b.forwards.List(),
		Listening: b.listening(),
	}
}

// listening lists the ports the command listens on inside, leaving out the namespace's own.
func (b *backend) listening() []uint16 {
	listeners, err := b.ns.Listeners()
	if err != nil {
		return nil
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

	return procnet.Ports(theirs)
}

func (b *backend) AddIngress(request control.IngressRequest) (forward.Forward, error) {
	if request.Port == 0 {
		return forward.Forward{}, errors.New("no port to carry the host port to")
	}

	return b.forwards.Add(request.HostAddress, request.HostPort, request.Port)
}

func (b *backend) RemoveIngress(hostPort uint16) error {
	return b.forwards.Remove(hostPort)
}
