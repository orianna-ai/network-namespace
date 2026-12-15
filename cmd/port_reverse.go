package cmd

import (
	"fmt"

	"github.com/spf13/cobra"

	"github.com/orianna-ai/network-namespace/internal/control"
)

var (
	portReverseList   bool
	portReverseRemove uint16
)

var portReverseCmd = &cobra.Command{
	Use:   "reverse --name NAME PORT[:HOST_PORT] | --list | --remove PORT",
	Short: "Carry a port inside to a host port",
	Long:  "Listen on a port on localhost inside the namespace, and carry each connection to a port on the host's localhost, the same port unless one is given. With --list, list the reverses, including those --reverse-all and --docker keep, and with --remove, remove one.",
	Args: func(cmd *cobra.Command, args []string) error {
		if portReverseList || cmd.Flags().Changed("remove") {
			return cobra.NoArgs(cmd, args)
		}

		return cobra.ExactArgs(1)(cmd, args)
	},
	RunE: func(cmd *cobra.Command, args []string) error {
		c := client()

		switch {
		case portReverseList:
			status, err := c.Status()
			if err != nil {
				return err
			}

			for _, r := range status.Reverses {
				fmt.Fprintf(cmd.OutOrStdout(), "%d -> %s (%s)\n", r.Port, r.Target, r.Owner)
			}

			return nil

		case cmd.Flags().Changed("remove"):
			return c.RemoveReverse(portReverseRemove)
		}

		spec, err := parseReverse(args[0])
		if err != nil {
			return err
		}

		_, err = c.AddReverse(control.ReverseRequest{Port: spec.port, HostPort: spec.hostPort})

		return err
	},
}

func init() {
	portCmd.AddCommand(portReverseCmd)

	portReverseCmd.Flags().BoolVar(&portReverseList, "list", false, "list the reverses")
	portReverseCmd.Flags().Uint16Var(&portReverseRemove, "remove", 0, "remove the reverse of this port")
	portReverseCmd.MarkFlagsMutuallyExclusive("list", "remove")
}
