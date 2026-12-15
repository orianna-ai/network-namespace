package cmd

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strconv"

	"github.com/spf13/pflag"

	"github.com/orianna-ai/network-namespace/internal/api"
)

// specFlags are the flags that describe a namespace to create.
type specFlags struct {
	file     string
	inbound  []string
	outbound []string
	subnet   string
	mtu      int
}

func (f *specFlags) register(flags *pflag.FlagSet) {
	flags.StringVarP(&f.file, "filename", "f", "", "a namespace as JSON, as get prints it, or - for stdin")
	flags.StringArrayVar(&f.inbound, "inbound", nil, "route a host port to a port inside, as [[external_ip:]external_port:]internal_port, repeated for each one")
	flags.StringSliceVar(&f.outbound, "outbound", nil, "route out to internet[:external_port], host[:[external_port:]internal_port] or docker:EXTERNAL_IP, repeated for each one")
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

	for _, s := range f.inbound {
		route, err := api.ParseInboundRoute(s)
		if err != nil {
			return api.Spec{}, err
		}

		spec.Routes = append(spec.Routes, route)
	}

	for _, s := range f.outbound {
		route, err := api.ParseOutboundRoute(s)
		if err != nil {
			return api.Spec{}, err
		}

		spec.AddRoute(route)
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
func readNamespace(path string) (api.Namespace, error) {
	file := os.Stdin

	if path != "-" {
		var err error
		if file, err = os.Open(path); err != nil {
			return api.Namespace{}, err
		}
		defer file.Close()
	}

	namespace, err := api.DecodeNamespace(file)
	if err != nil {
		return api.Namespace{}, fmt.Errorf("%s: %w", path, err)
	}

	return namespace, nil
}

// printJSON prints `v` as indented JSON.
func printJSON(w io.Writer, v any) error {
	encoder := json.NewEncoder(w)
	encoder.SetIndent("", "  ")

	return encoder.Encode(v)
}
