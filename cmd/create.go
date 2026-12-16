package cmd

import (
	"cmp"
	"errors"
	"fmt"
	"os"
	"strconv"

	"github.com/spf13/cobra"

	"github.com/orianna-ai/network-namespace/internal/api"
	"github.com/orianna-ai/network-namespace/internal/client"
)

var (
	createFile   string
	createSubnet string
	createMTU    int
)

var createCmd = &cobra.Command{
	Use:   "create NAME [-f FILE] [--subnet SUBNET] [--mtu MTU]",
	Short: "Create a network namespace",
	Long: `Create the namespace NAME and print it as JSON. A new namespace has no routes: add
them with route, or give them here with -f. If NAME is already running, create isn't an error: it
leaves the namespace running and adds -f's routes to it.

-f FILE is a namespace as JSON, in the form get prints, or - for stdin. Its routes, subnet and mtu
are used, and its name, if given, must be NAME. status is ignored.

--subnet is a private IPv4 subnet, from /8 to /29, inside 10.0.0.0/8, 172.16.0.0/12,
192.168.0.0/16 or 100.64.0.0/10, with no host bits set, as 10.8.0.0/24. --mtu is from 68 to
65520. Neither can change on a running namespace: delete it first.

Concurrent creates of one name are safe: one creates the namespace, and the others add their
routes to it.`,
	DisableFlagsInUseLine: true,
	Example: `  network-namespace create web
  network-namespace create web -f web.json
  network-namespace create web --subnet 10.8.0.0/24`,
	Args: cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		name := args[0]
		if err := api.ValidateName(name); err != nil {
			return err
		}

		var spec api.NamespaceSpec

		if createFile != "" {
			var err error
			if spec, err = readSpec(createFile, name); err != nil {
				return err
			}
		}

		spec.Subnet = cmp.Or(createSubnet, spec.Subnet)
		spec.MTU = cmp.Or(createMTU, spec.MTU)

		if err := spec.WithDefaults().Validate(); err != nil {
			return err
		}

		namespace, err := client.Create(namespacesDir, name, spec)
		if err != nil {
			return err
		}

		return printJSON(cmd.OutOrStdout(), namespace)
	},
}

func init() {
	rootCmd.AddCommand(createCmd)

	flags := createCmd.Flags()
	flags.StringVarP(&createFile, "filename", "f", "",
		"a namespace as JSON in `FILE`, or - for stdin")
	flags.StringVar(&createSubnet, "subnet", "",
		"the private IPv4 `SUBNET` between the namespace and its gateway (default "+
			api.DefaultSubnet+")")
	flags.IntVar(&createMTU, "mtu", 0,
		"the `MTU` between the namespace and its gateway, from "+strconv.Itoa(api.MinMTU)+" to "+
			strconv.Itoa(api.MaxMTU)+" (default "+strconv.Itoa(api.DefaultMTU)+")")

	once(flags)
}

// readSpec reads the spec of the namespace `name` from the namespace as JSON at `path`, or stdin if
// it's -, without duplicate routes. The JSON can leave out the name, but can't name another.
func readSpec(path, name string) (api.NamespaceSpec, error) {
	namespace, err := readNamespace(path)
	if err != nil {
		return api.NamespaceSpec{}, err
	}

	if namespace.Name != "" && namespace.Name != name {
		return api.NamespaceSpec{}, fmt.Errorf(
			"%s describes %s, not %s",
			path,
			namespace.Name,
			name,
		)
	}

	return namespace.WithoutDuplicates(), nil
}

// readNamespace reads a namespace as JSON from `path`, or stdin if it's -.
func readNamespace(path string) (api.Namespace, error) {
	file, source := os.Stdin, "stdin"

	if path != "-" {
		var err error
		if file, err = os.Open(path); err != nil {
			return api.Namespace{}, err
		}
		defer file.Close()

		source = path
	}

	var namespace api.Namespace

	err := api.Decode(file, &namespace)
	if errors.Is(err, api.ErrEmpty) {
		return api.Namespace{}, fmt.Errorf("%s is empty", source)
	}

	if err != nil {
		return api.Namespace{}, fmt.Errorf("%s: %w", source, err)
	}

	return namespace, nil
}
