//go:build linux

package cmd

import (
	"github.com/spf13/cobra"

	"github.com/orianna-ai/network-namespace/internal/api"
	"github.com/orianna-ai/network-namespace/internal/client"
)

// getCmd is the get command.
var getCmd = &cobra.Command{
	Use:   "get NAME",
	Short: "Print a network namespace as JSON",
	Long: `Print the running namespace NAME as JSON:

  {
    "name": "web",
    "routes": {
      "from-host-3000": {
        "from_host": {
          "external_ip": "127.0.0.1",
          "external_port": 32001,
          "internal_port": 3000
        }
      },
      "to-internet": {
        "to_internet": {
          "blocked_cidrs": [
            "0.0.0.0/8",
            "10.0.0.0/8",
            ...
          ]
        }
      }
    },
    "subnet": "192.168.127.0/24",
    "mtu": 65520,
    "status": {
      "pid": 4123,
      "ip": "192.168.127.2",
      "gateway_ip": "192.168.127.1",
      "dir": "/home/me/.network-namespace/namespace/web",
      "listening_ports": [
        3000
      ]
    }
  }

routes are the namespace's routes as they run, by name, with the values they picked filled in:
the host port and external_ip of a from-host route given none, the default blocked_cidrs of a
to-internet route, and the internal_port, external_ip and docker_host of a to-docker route. A
from-host route for every port, one with no internal_port, shows the ports it forwards as
forwarded_ports, a list of {"internal_port": P, "external_port": HOST_PORT} sorted by P, with
none while nothing listens; each port in listening_ports is in it unless a from-host route for
that port carries it.
status is what's running: its helper's pid, which every command inside descends from, its ip,
the gateway_ip that reaches the host, dir, the folder with its sockets, lock and log, and
listening_ports, the TCP ports listening inside on any address, sorted: commands' and those the
namespace's containers publish, but not the port of a to-docker route's Docker API. It's TCP only:
a UDP socket is never listed. wait waits for ports to show in it.`,
	DisableFlagsInUseLine: true,
	Example: `  network-namespace get web
  network-namespace get web | jq '.routes["from-host-3000"].from_host.external_port'
  network-namespace get web | jq '.routes["from-host"].from_host.forwarded_ports[]
    | select(.internal_port == 9222).external_port'`,
	Args: cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		if err := api.ValidateName(args[0]); err != nil {
			return err
		}

		namespace, err := client.New(rootDir, args[0]).Get(cmd.Context())
		if err != nil {
			return err
		}

		return printJSON(cmd.OutOrStdout(), namespace)
	},
}

func init() {
	rootCmd.AddCommand(getCmd)
}
