//go:build linux || darwin

package cmd

import (
	"errors"
	"os"

	"github.com/spf13/cobra"

	"github.com/orianna-ai/network-namespace/internal/api"
	"github.com/orianna-ai/network-namespace/internal/client"
)

// replaceFile is replace's -f: a file of the namespace as JSON, or - for stdin.
var replaceFile string

// replaceCmd is the replace command.
var replaceCmd = &cobra.Command{
	Use:   "replace NAME -f FILE",
	Short: "Make a network namespace what a file says, creating it if it isn't running",
	Long: `Make the namespace NAME exactly what FILE says, and print it as JSON. Routes not in FILE
are removed, and FILE's are added; commands running inside keep running. If NAME isn't running,
replace creates it from FILE, so a service can call it on first start and on every redeploy alike.
Concurrent replaces and creates of one name are safe.

FILE is a namespace as JSON, in the form get prints, or - for stdin. Its name, if given, must be
NAME, and its status is ignored. Values get shows that a route picked, such as a from-host
route's external_port or a to-docker route's external_ip, are kept: leave a field out to pick
again. A running namespace's subnet and mtu can't change: delete it first.`,
	DisableFlagsInUseLine: true,
	Example: `  # First start, and every redeploy: the same command.
  network-namespace replace web -f web.json

  # A redeploy that reads the routes from stdin.
  echo '{"routes": [{"to_internet": {}}]}' | network-namespace replace web -f -

  # Edit the running namespace: drop its route to the internet.
  network-namespace get web | jq 'del(.routes[] | select(.to_internet))' |
    network-namespace replace web -f -`,
	Args: cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		name := args[0]
		if err := api.ValidateName(name); err != nil {
			return err
		}

		if replaceFile == "" {
			return errors.New("give the namespace with -f FILE, or -f - for stdin")
		}

		spec, err := api.ReadSpec(replaceFile, name, cmd.InOrStdin())
		if err != nil {
			return err
		}

		spec = spec.WithDockerHost(os.Getenv("DOCKER_HOST"))
		if err := spec.WithDefaults().Validate(); err != nil {
			return err
		}

		namespace, err := client.Replace(cmd.Context(), namespacesDir, name, spec)
		if err != nil {
			return err
		}

		return printJSON(cmd.OutOrStdout(), namespace)
	},
}

func init() {
	rootCmd.AddCommand(replaceCmd)

	replaceCmd.Flags().StringVarP(&replaceFile, "filename", "f", "",
		"the namespace as JSON in `FILE`, or - for stdin")
}
