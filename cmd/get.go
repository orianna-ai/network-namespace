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
      "from-host": {
        "from_host": {}
      },
      "from-host-3000": {
        "from_host": {
          "internal_port": 3000
        }
      },
      "to-internet": {
        "to_internet": {}
      }
    },
    "subnet": "192.168.127.0/24",
    "mtu": 65520,
    "status": {
      "pid": 4123,
      "ip": "192.168.127.2",
      "gateway_ip": "192.168.127.1",
      "dir": "/home/me/.network-namespace/namespace/web",
      "routes": {
        "from-host": [
          {
            "from_host": {
              "external_ip": "127.0.0.1",
              "external_port": 41733,
              "internal_port": 9222
            }
          }
        ],
        "from-host-3000": [
          {
            "from_host": {
              "external_ip": "127.0.0.1",
              "external_port": 32001,
              "internal_port": 3000
            }
          }
        ],
        "to-internet": [
          {
            "to_internet": {
              "blocked_cidrs": [
                "0.0.0.0/8",
                "10.0.0.0/8",
                ...
              ]
            }
          }
        ]
      },
      "listening_ports": [
        3000,
        9222
      ]
    }
  }

routes are the namespace's routes, by name, exactly as they were given: nothing the namespace
picked appears there. status is what's running: its helper's pid, which every command inside
descends from, its ip, the gateway_ip that reaches the host, dir, the folder with its sockets,
lock and log, routes and listening_ports.

status.routes has a key for each name in routes, and lists the routes that route runs, each as
a route with every value filled in: a from-host route's external_ip and the host port it picked,
a to-docker route's docker_host, internal_port and external_ip, a to-internet route's every
blocked range in blocked_cidrs, and a to-host route's external_port. Each route runs one route,
but a from-host route for every port, which runs one from-host route for each port it forwards,
sorted by internal_port, and none while nothing listens; a port that a from-host route for that
port carries is that route's alone. So the host port that reaches port P inside is

  .status.routes[][] | select(.from_host.internal_port == P) | .from_host.external_port

whichever route carries it.

status.listening_ports are the TCP ports listening inside on any address, sorted: commands' and
those the namespace's containers publish, but not the port of a to-docker route's Docker API.
It's TCP only: a UDP socket is never listed. wait waits for ports to show in it. get forwards the
ports it lists before it answers, so a from-host route for every port has a host port in
status.routes for each.`,
	DisableFlagsInUseLine: true,
	Example: `  network-namespace get web
  network-namespace get web |
    jq '.status.routes[][] | select(.from_host.internal_port == 3000) | .from_host.external_port'`,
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
