package cmd

import (
	"fmt"
	"slices"

	"github.com/spf13/cobra"

	"github.com/orianna-ai/network-namespace/internal/api"
	"github.com/orianna-ai/network-namespace/internal/client"
)

var (
	updateFile          string
	updateAddIngress    []string
	updateRemoveIngress []uint
	updateAllow         []string
	updateDeny          []string
)

var updateCmd = &cobra.Command{
	Use:   "update NAME [-f FILE] [--add-ingress RULE]... [--remove-ingress HOST_PORT]... [--allow TO]... [--deny TO]...",
	Short: "Change a network namespace's ingress and egress",
	Long: `Change a running network namespace's ingress and egress, and print it as JSON.

With -f, the namespace's spec becomes the file's. The other flags change the spec as it is: --add-ingress and --remove-ingress add and remove ingress rules, the latter by the host port it listens on, and --allow and --deny add and remove egress to internet or host.

Ingress that stays keeps listening, with its connections, and egress applies to new connections.`,
	Example: `  network-namespace update web --add-ingress 0:8081 --allow host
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
		} else if len(updateRemoveIngress) > 0 {
			// Remove by the host ports the rules were given.
			spec.IngressRules = namespace.Status.IngressRules
		}

		for _, hostPort := range updateRemoveIngress {
			before := len(spec.IngressRules)
			spec.IngressRules = slices.DeleteFunc(spec.IngressRules, func(rule api.IngressRule) bool { return uint(rule.HostPort) == hostPort })

			if len(spec.IngressRules) == before {
				return fmt.Errorf("no ingress listens on host port %d", hostPort)
			}
		}

		for _, s := range updateAddIngress {
			rule, err := api.ParseIngressRule(s)
			if err != nil {
				return err
			}

			spec.IngressRules = append(spec.IngressRules, rule)
		}

		for _, kind := range updateAllow {
			rule, err := api.ParseEgressRule(kind)
			if err != nil {
				return err
			}

			spec.AllowEgress(rule)
		}

		for _, kind := range updateDeny {
			if _, err := api.ParseEgressRule(kind); err != nil {
				return err
			}

			spec.DenyEgress(kind)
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
	flags.StringArrayVar(&updateAddIngress, "add-ingress", nil, "add an ingress rule, as [[host_address:]host_port:]port")
	flags.UintSliceVar(&updateRemoveIngress, "remove-ingress", nil, "remove the ingress rule on this host port")
	flags.StringSliceVar(&updateAllow, "allow", nil, "allow egress to internet or host")
	flags.StringSliceVar(&updateDeny, "deny", nil, "deny egress to internet or host")
}
