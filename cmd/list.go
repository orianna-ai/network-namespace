package cmd

import (
	"fmt"
	"strings"
	"text/tabwriter"

	"github.com/spf13/cobra"

	"github.com/orianna-ai/network-namespace/internal/client"
)

var listCmd = &cobra.Command{
	Use:   "list",
	Short: "List the network namespaces running",
	Long: `List the running namespaces, one per line, with their pid, address and routes, each
route in the form the route command takes it:

  NAME  PID   ADDRESS        ROUTES
  web   4123  192.168.127.2  to-internet, to-host --internal-port 5432

Use get for one namespace as JSON. A namespace that doesn't answer is listed with "?" for its
pid, address and routes, and why on stderr.`,
	DisableFlagsInUseLine: true,
	Args:                  cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		listed, err := client.List(namespacesDir)
		if err != nil {
			return err
		}

		w := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 4, 2, ' ', 0)
		fmt.Fprintln(w, "NAME\tPID\tADDRESS\tROUTES")

		for _, entry := range listed {
			if entry.Err != nil {
				fmt.Fprintf(w, "%s\t?\t?\t?\n", entry.Name)
				fmt.Fprintf(cmd.ErrOrStderr(), "network-namespace: %s: %v\n", entry.Name, entry.Err)

				continue
			}

			status := entry.Namespace.Status

			var routes []string
			for _, route := range status.Routes {
				routes = append(routes, route.String())
			}

			fmt.Fprintf(
				w,
				"%s\t%d\t%s\t%s\n",
				entry.Name,
				status.Pid,
				status.Address,
				orNone(strings.Join(routes, ", ")),
			)
		}

		return w.Flush()
	},
}

// orNone is `s`, or "-" if it's empty.
func orNone(s string) string {
	if s == "" {
		return "-"
	}

	return s
}

func init() {
	rootCmd.AddCommand(listCmd)
}
