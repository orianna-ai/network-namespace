package cmd

import (
	"encoding/json"
	"fmt"
	"os"
	"strconv"

	"github.com/spf13/cobra"

	"github.com/orianna-ai/network-namespace/internal/control"
)

var clientName string

func client() (*control.Client, error) {
	if clientName == "" {
		return nil, fmt.Errorf("--name is required")
	}
	return control.NewClient(control.SocketPath(clientName)), nil
}

func printJSON(v any) error {
	encoder := json.NewEncoder(os.Stdout)
	encoder.SetIndent("", "  ")
	return encoder.Encode(v)
}

var portsCmd = &cobra.Command{
	Use:   "ports --name NAME",
	Short: "List the ports the command listens on inside a running namespace",
	Args:  cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		c, err := client()
		if err != nil {
			return err
		}
		ports, err := c.Ports()
		if err != nil {
			return err
		}
		for _, port := range ports {
			fmt.Println(port)
		}
		return nil
	},
}

var publishCmd = &cobra.Command{
	Use:   "publish --name NAME [[host_address:]host_port:]port",
	Short: "Publish a port inside a running namespace on the host",
	Long: `Publish a port inside a running namespace on the host, and print the host port. A host port of
0 picks a free one.`,
	Args: cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		c, err := client()
		if err != nil {
			return err
		}
		spec, err := parsePublish(args[0])
		if err != nil {
			return err
		}
		publication, err := c.Publish(control.PublishRequest{
			HostAddress: spec.hostAddress, HostPort: spec.hostPort, Port: spec.port,
		})
		if err != nil {
			return err
		}
		fmt.Println(publication.HostPort)
		return nil
	},
}

var unpublishCmd = &cobra.Command{
	Use:   "unpublish --name NAME host_port",
	Short: "Stop publishing a host port",
	Args:  cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		c, err := client()
		if err != nil {
			return err
		}
		hostPort, err := strconv.ParseUint(args[0], 10, 16)
		if err != nil {
			return err
		}
		return c.Unpublish(uint16(hostPort))
	},
}

var statusCmd = &cobra.Command{
	Use:   "status --name NAME",
	Short: "Describe a running namespace",
	Args:  cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		c, err := client()
		if err != nil {
			return err
		}
		status, err := c.Status()
		if err != nil {
			return err
		}
		return printJSON(status)
	},
}

func init() {
	for _, c := range []*cobra.Command{portsCmd, publishCmd, unpublishCmd, statusCmd} {
		c.Flags().StringVar(&clientName, "name", "", "the namespace's name")
		rootCmd.AddCommand(c)
	}
}
