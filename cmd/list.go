package cmd

import (
	"cmp"
	"fmt"
	"strings"
	"text/tabwriter"

	"github.com/spf13/cobra"

	"github.com/orianna-ai/network-namespace/internal/client"
)

var listCmd = &cobra.Command{
	Use:   "list",
	Short: "List the network namespaces running",
	Args:  cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		namespaces, err := client.List()
		if err != nil {
			return err
		}

		w := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 4, 2, ' ', 0)
		fmt.Fprintln(w, "NAME\tPID\tADDRESS\tINGRESS\tEGRESS")

		for _, namespace := range namespaces {
			var ingress, egress []string

			for _, rule := range namespace.Status.IngressRules {
				for _, port := range rule.Ports {
					ingress = append(ingress, fmt.Sprintf("%d->%d", port.ExternalPort, port.InternalPort))
				}
			}

			for _, rule := range namespace.Spec.EgressRules {
				var peers, ports []string
				for _, peer := range rule.To {
					peers = append(peers, peer.Kind())
				}
				for _, port := range rule.Ports {
					ports = append(ports, fmt.Sprintf("%d->%d", port.InternalPort, cmp.Or(port.ExternalPort, port.InternalPort)))
				}
				egress = append(egress, strings.Join(append([]string{strings.Join(peers, "+")}, ports...), ":"))
			}

			fmt.Fprintf(w, "%s\t%d\t%s\t%s\t%s\n", namespace.Name, namespace.Status.Pid, namespace.Status.Address,
				orNone(strings.Join(ingress, ",")), orNone(strings.Join(egress, ",")))
		}

		return w.Flush()
	},
}

func orNone(s string) string {
	if s == "" {
		return "-"
	}

	return s
}

func init() {
	rootCmd.AddCommand(listCmd)
}
