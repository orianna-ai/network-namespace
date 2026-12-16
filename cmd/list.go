package cmd

import (
	"fmt"
	"io"
	"strings"
	"text/tabwriter"

	"github.com/spf13/cobra"

	"github.com/orianna-ai/network-namespace/internal/client"
)

// listOutput is list's --output: table or json.
var listOutput string

var listCmd = &cobra.Command{
	Use:   "list [-o json]",
	Short: "List the network namespaces running",
	Long: `List the running namespaces, one per line, with their pid, address and routes, each
route in the form the route command takes it:

  NAME  PID   ADDRESS        ROUTES
  web   4123  192.168.127.2  to-internet, to-host --internal-port 5432

With -o json, print a JSON array instead, each element the namespace as get prints it, sorted by
name, and [] if none are running:

  [
    {"name": "web", "routes": [{"to_internet": {}}], "status": {"pid": 4123, ...}}
  ]

A namespace that doesn't answer is listed with "?" for its pid, address and routes, or in JSON as
{"name": "web", "error": "..."}, and why on stderr.`,
	DisableFlagsInUseLine: true,
	Args:                  cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		if listOutput != "table" && listOutput != "json" {
			return fmt.Errorf("-o %q isn't an output: use table or json", listOutput)
		}

		listed, err := client.List(namespacesDir)
		if err != nil {
			return err
		}

		for _, entry := range listed {
			if entry.Err != nil {
				fmt.Fprintf(cmd.ErrOrStderr(), "network-namespace: %s: %v\n", entry.Name, entry.Err)
			}
		}

		if listOutput == "json" {
			return printJSON(cmd.OutOrStdout(), listed)
		}

		return printTable(cmd.OutOrStdout(), listed)
	},
}

// printTable writes `listed` to `w` as a table with a row per namespace.
func printTable(w io.Writer, listed []client.Listed) error {
	table := tabwriter.NewWriter(w, 0, 4, 2, ' ', 0)
	fmt.Fprintln(table, "NAME\tPID\tADDRESS\tROUTES")

	for _, entry := range listed {
		if entry.Err != nil {
			fmt.Fprintf(table, "%s\t?\t?\t?\n", entry.Name)
			continue
		}

		status := entry.Namespace.Status

		var routes []string
		for _, route := range status.Routes {
			routes = append(routes, route.String())
		}

		fmt.Fprintf(
			table,
			"%s\t%d\t%s\t%s\n",
			entry.Name,
			status.Pid,
			status.Address,
			orNone(strings.Join(routes, ", ")),
		)
	}

	return table.Flush()
}

// orNone is `s`, or "-" if it's empty.
func orNone(s string) string {
	if s == "" {
		return "-"
	}

	return s
}

func init() {
	listCmd.Flags().StringVarP(
		&listOutput,
		"output",
		"o",
		"table",
		"print `FORMAT`: table, or json for an array of namespaces as get prints them",
	)
	rootCmd.AddCommand(listCmd)
}
