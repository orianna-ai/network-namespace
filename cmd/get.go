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
    "routes": [
      {
        "from_host": {
          "external_port": 0,
          "internal_port": 3000
        }
      },
      {
        "to_internet": {}
      }
    ],
    "subnet": "192.168.127.0/24",
    "mtu": 65520,
    "status": {
      "pid": 4123,
      "address": "192.168.127.2",
      "gateway": "192.168.127.1",
      "routes": [
        {
          "from_host": {
            "external_ip": "127.0.0.1",
            "external_port": 32001,
            "internal_port": 3000
          }
        },
        {
          "to_internet": {}
        }
      ],
      "dir": "/home/me/.network-namespace/namespace/web",
      "listening_ports": [
        3000
      ]
    }
  }

routes, subnet and mtu are what the namespace was given, and create -f and route -f take them
back. An external_port of 0 asks for a free port. status is what's running: its helper's pid,
which every command inside descends from, its address, the gateway address that reaches the host,
its routes with the host ports from-host routes picked, dir, the folder with its sockets, lock and
log, and listening_ports, the ports listening on localhost inside: commands' and those the
namespace's containers publish.`,
	DisableFlagsInUseLine: true,
	Example: `  network-namespace get web
  network-namespace get web | jq '.status.routes[].from_host.external_port // empty'`,
	Args: cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		if err := api.ValidateName(args[0]); err != nil {
			return err
		}

		namespace, err := client.New(namespacesDir, args[0]).Get(cmd.Context())
		if err != nil {
			return err
		}

		return printJSON(cmd.OutOrStdout(), namespace)
	},
}

func init() {
	rootCmd.AddCommand(getCmd)
}
