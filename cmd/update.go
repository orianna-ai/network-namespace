package cmd

import (
	"fmt"
	"slices"

	"github.com/spf13/cobra"

	"github.com/orianna-ai/network-namespace/internal/api"
	"github.com/orianna-ai/network-namespace/internal/client"
)

var (
	updateFile           string
	updateAddInbound     []string
	updateRemoveInbound  []uint
	updateAddOutbound    []string
	updateRemoveOutbound []string
)

var updateCmd = &cobra.Command{
	Use:   "update NAME [-f FILE] [--add-inbound ROUTE]... [--remove-inbound HOST_PORT]... [--add-outbound ROUTE]... [--remove-outbound KIND]...",
	Short: "Change a network namespace's routes",
	Long: `Change a running network namespace's routes, and print it as JSON.

With -f, the namespace's spec becomes the file's. The other flags change the spec as it is: --add-inbound adds a route from a host port to a port inside, as [[ip:]host_port:]port, --remove-inbound removes one by the host port it listens on, --add-outbound adds a route out to internet[:port], host[:[host_port:]port] or docker:ADDRESS, and --remove-outbound removes every route out to internet, host or docker.

Inbound routes that stay keep listening, with their connections, and outbound routes apply to new connections.`,
	Example: `  network-namespace update web --add-inbound 0:8081 --add-outbound host
  network-namespace get web > web.json && $EDITOR web.json && network-namespace update web -f web.json`,
	Args: cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		c := client.New(args[0])

		namespace, err := c.Get()
		if err != nil {
			return err
		}

		spec := namespace.Spec

		if updateFile != "" {
			file, err := readNamespace(updateFile)
			if err != nil {
				return err
			}

			if file.Name != "" && file.Name != args[0] {
				return fmt.Errorf("%s describes %s, not %s", updateFile, file.Name, args[0])
			}

			spec = file.Spec
		} else if len(updateRemoveInbound) > 0 {
			// Remove by the host ports the routes listen on.
			spec.Routes = slices.Clone(namespace.Status.Routes)
		}

		for _, port := range updateRemoveInbound {
			before := len(spec.Routes)

			spec.Routes = slices.DeleteFunc(spec.Routes, func(route api.Route) bool {
				return route.Inbound() && uint(route.From.Host.Port) == port
			})

			if len(spec.Routes) == before {
				return fmt.Errorf("no inbound route listens on host port %d", port)
			}
		}

		for _, s := range updateAddInbound {
			route, err := api.ParseInboundRoute(s)
			if err != nil {
				return err
			}

			spec.Routes = append(spec.Routes, route)
		}

		for _, s := range updateAddOutbound {
			route, err := api.ParseOutboundRoute(s)
			if err != nil {
				return err
			}

			spec.AddRoute(route)
		}

		for _, kind := range updateRemoveOutbound {
			if !slices.Contains([]string{api.KindInternet, api.KindHost, api.KindDocker}, kind) {
				return fmt.Errorf("remove outbound %q: want %q, %q or %q", kind, api.KindInternet, api.KindHost, api.KindDocker)
			}

			spec.RemoveRoutesTo(kind)
		}

		updated, err := c.Update(spec)
		if err != nil {
			return err
		}

		return printJSON(cmd.OutOrStdout(), updated)
	},
}

func init() {
	rootCmd.AddCommand(updateCmd)

	flags := updateCmd.Flags()
	flags.StringVarP(&updateFile, "filename", "f", "", "the namespace's new spec, as JSON as get prints it, or - for stdin")
	flags.StringArrayVar(&updateAddInbound, "add-inbound", nil, "add a route from a host port to a port inside, as [[ip:]host_port:]port")
	flags.UintSliceVar(&updateRemoveInbound, "remove-inbound", nil, "remove the inbound route on this host port")
	flags.StringSliceVar(&updateAddOutbound, "add-outbound", nil, "add a route out to internet[:port], host[:[host_port:]port] or docker:ADDRESS")
	flags.StringSliceVar(&updateRemoveOutbound, "remove-outbound", nil, "remove every route out to internet, host or docker")
}
