package cmd

import (
	"github.com/spf13/cobra"

	"github.com/orianna-ai/network-namespace/internal/client"
)

var execCmd = &cobra.Command{
	Use:   "exec NAME -- COMMAND [ARG...]",
	Short: "Run a command in a network namespace",
	Long: `Run COMMAND in the running namespace NAME, with exec's stdin, stdout, stderr,
working directory and environment, and exit with its exit status, or 128+N if signal N ended it.
SIGINT, SIGTERM, SIGHUP and SIGQUIT sent to exec go to the command.

Inside, NETWORK_NAMESPACE is NAME. With a route to Docker, DOCKER_HOST is the Docker API inside.
Without one, a DOCKER_HOST on the host's loopback is moved to the gateway, which a route to the
host reaches.`,
	Example: `  network-namespace exec web -- npm run dev
  network-namespace exec web -- sh -c 'curl -s localhost:3000'`,
	Args: cobra.MinimumNArgs(2),
	RunE: func(cmd *cobra.Command, args []string) error {
		code, err := client.New(namespacesDir, args[0]).Exec(args[1:])
		if err != nil {
			return err
		}

		return &exitError{code: code}
	},
}

func init() {
	rootCmd.AddCommand(execCmd)
}
