//go:build linux || darwin

package cmd

import (
	"fmt"

	"github.com/spf13/cobra"

	"github.com/orianna-ai/network-namespace/internal/client"
)

// listCmd is the list command.
var listCmd = &cobra.Command{
	Use:   "list",
	Short: "Print the network namespaces running as JSON",
	Long: `Print the running namespaces as a JSON array, sorted by name, each element the namespace
as get prints it, and [] if none are running:

  [
    {
      "name": "web",
      "routes": {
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
        ...
      }
    }
  ]

A namespace that doesn't answer is listed with its name and why, and the reason is also written
to stderr:

  {
    "name": "web",
    "error": "..."
  }`,
	DisableFlagsInUseLine: true,
	Example: `  network-namespace list
  network-namespace list | jq -r '.[].name'`,
	Args: cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		listed, err := client.List(cmd.Context(), rootDir)
		if err != nil {
			return err
		}

		for _, entry := range listed {
			if entry.Err != nil {
				fmt.Fprintf(cmd.ErrOrStderr(), "network-namespace: %s: %v\n", entry.Name, entry.Err)
			}
		}

		return printJSON(cmd.OutOrStdout(), listed)
	},
}

func init() {
	rootCmd.AddCommand(listCmd)
}
