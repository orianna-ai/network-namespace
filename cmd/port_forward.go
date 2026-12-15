package cmd

import (
	"fmt"
	"net"
	"strconv"

	"github.com/spf13/cobra"

	"github.com/orianna-ai/network-namespace/internal/control"
)

var (
	portForwardList   bool
	portForwardRemove uint16
)

var portForwardCmd = &cobra.Command{
	Use:   "forward --name NAME [[HOST_ADDRESS:]HOST_PORT:]PORT | --list | --remove HOST_PORT",
	Short: "Carry a host port to a port inside",
	Long:  "Listen on a host port, every address unless one is given, and carry each connection to a port on localhost inside the namespace, then print the host port. A host port of 0 picks a free one, and a lone port is forwarded from the same host port. With --list, list the forwards, and with --remove, remove one.",
	Args: func(cmd *cobra.Command, args []string) error {
		if portForwardList || cmd.Flags().Changed("remove") {
			return cobra.NoArgs(cmd, args)
		}

		return cobra.ExactArgs(1)(cmd, args)
	},
	RunE: func(cmd *cobra.Command, args []string) error {
		c := client()

		switch {
		case portForwardList:
			status, err := c.Status()
			if err != nil {
				return err
			}

			for _, f := range status.Forwards {
				fmt.Fprintf(cmd.OutOrStdout(), "%s -> %d\n", net.JoinHostPort(f.HostAddress, strconv.Itoa(int(f.HostPort))), f.Port)
			}

			return nil

		case cmd.Flags().Changed("remove"):
			return c.RemoveForward(portForwardRemove)
		}

		spec, err := parseForward(args[0])
		if err != nil {
			return err
		}

		forward, err := c.AddForward(control.ForwardRequest{HostAddress: spec.hostAddress, HostPort: spec.hostPort, Port: spec.port})
		if err != nil {
			return err
		}

		fmt.Fprintln(cmd.OutOrStdout(), forward.HostPort)

		return nil
	},
}

func init() {
	portCmd.AddCommand(portForwardCmd)

	portForwardCmd.Flags().BoolVar(&portForwardList, "list", false, "list the forwards")
	portForwardCmd.Flags().Uint16Var(&portForwardRemove, "remove", 0, "remove the forward from this host port")
	portForwardCmd.MarkFlagsMutuallyExclusive("list", "remove")
}
