package cmd

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"

	"github.com/spf13/pflag"

	"github.com/orianna-ai/network-namespace/internal/api"
)

// specFlags are the flags that describe a namespace to create.
type specFlags struct {
	file           string
	ingress        []string
	egress         []string
	dockerAddress  string
	dockerUpstream string
	subnet         string
	mtu            int
}

func (f *specFlags) register(flags *pflag.FlagSet) {
	flags.StringVarP(&f.file, "filename", "f", "", "a namespace as JSON, as get prints it, or - for stdin")
	flags.StringArrayVar(&f.ingress, "ingress", nil, "carry a host port to a port inside, as [[host_address:]host_port:]port, repeated for each one")
	flags.StringSliceVar(&f.egress, "egress", nil, "what commands inside may reach: internet, host, or both")
	flags.StringVar(&f.dockerAddress, "docker-address", "", "serve DOCKER_HOST inside, publishing containers' ports on this host address")
	flags.StringVar(&f.dockerUpstream, "docker-upstream", "", "the Docker daemon, with --docker-address (default "+api.DefaultDockerUpstream+")")
	flags.StringVar(&f.subnet, "subnet", "", "the subnet between the namespace and its gateway (default "+api.DefaultSubnet+")")
	flags.IntVar(&f.mtu, "mtu", 0, "the namespace's MTU (default "+strconv.Itoa(api.DefaultMTU)+")")
}

// spec is the spec in --filename, if any, with the other flags added.
func (f *specFlags) spec(name string) (api.Spec, error) {
	var spec api.Spec

	if f.file != "" {
		namespace, err := readNamespace(f.file)
		if err != nil {
			return api.Spec{}, err
		}

		if namespace.Name != "" && name != "" && namespace.Name != name {
			return api.Spec{}, fmt.Errorf("%s describes %s, not %s", f.file, namespace.Name, name)
		}

		spec = namespace.Spec
	}

	for _, s := range f.ingress {
		rule, err := parseIngress(s)
		if err != nil {
			return api.Spec{}, err
		}

		spec.Ingress = append(spec.Ingress, rule)
	}

	for _, to := range f.egress {
		spec.Egress = allow(spec.Egress, to)
	}

	if f.dockerAddress != "" {
		spec.Docker = &api.Docker{Address: f.dockerAddress, Upstream: f.dockerUpstream}
	}

	if f.subnet != "" {
		spec.Subnet = f.subnet
	}

	if f.mtu != 0 {
		spec.MTU = f.mtu
	}

	return spec, spec.WithDefaults().Validate()
}

// readNamespace reads a namespace as JSON from `path`, or stdin if it's -.
func readNamespace(path string) (api.NetworkNamespace, error) {
	var data []byte
	var err error

	if path == "-" {
		data, err = io.ReadAll(os.Stdin)
	} else {
		data, err = os.ReadFile(path)
	}

	if err != nil {
		return api.NetworkNamespace{}, err
	}

	var namespace api.NetworkNamespace

	decoder := json.NewDecoder(strings.NewReader(string(data)))
	decoder.DisallowUnknownFields()

	if err := decoder.Decode(&namespace); err != nil {
		return api.NetworkNamespace{}, fmt.Errorf("%s: %w", path, err)
	}

	return namespace, nil
}

// parseIngress parses an ingress rule, [[host_address:]host_port:]port. A lone port is carried from
// the same host port.
func parseIngress(s string) (api.IngressRule, error) {
	invalid := fmt.Errorf("%q isn't [[host_address:]host_port:]port", s)

	parts := strings.Split(s, ":")
	if len(parts) > 3 {
		return api.IngressRule{}, invalid
	}

	var ports []uint16

	for _, part := range parts[max(len(parts)-2, 0):] {
		port, err := strconv.ParseUint(part, 10, 16)
		if err != nil {
			return api.IngressRule{}, invalid
		}

		ports = append(ports, uint16(port))
	}

	rule := api.IngressRule{HostPort: ports[0], Port: ports[len(ports)-1]}
	if len(parts) == 3 {
		rule.HostAddress = parts[0]
	}

	if rule.Port == 0 {
		return api.IngressRule{}, invalid
	}

	return rule, nil
}

// allow adds an egress rule to `to`, if there isn't one.
func allow(rules []api.EgressRule, to string) []api.EgressRule {
	for _, rule := range rules {
		if rule.To == to {
			return rules
		}
	}

	return append(rules, api.EgressRule{To: to})
}

// deny removes the egress rules to `to`.
func deny(rules []api.EgressRule, to string) []api.EgressRule {
	var kept []api.EgressRule

	for _, rule := range rules {
		if rule.To != to {
			kept = append(kept, rule)
		}
	}

	return kept
}

// printJSON prints `v` as indented JSON.
func printJSON(w io.Writer, v any) error {
	encoder := json.NewEncoder(w)
	encoder.SetIndent("", "  ")

	return encoder.Encode(v)
}
