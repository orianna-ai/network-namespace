//go:build linux

package cmd

import (
	"errors"

	"github.com/spf13/cobra"

	"github.com/orianna-ai/network-namespace/internal/api"
	"github.com/orianna-ai/network-namespace/internal/client"
)

// execCmd is the exec command.
var execCmd = &cobra.Command{
	Use:   "exec NAME [--] COMMAND [ARG...]",
	Short: "Run a command in a network namespace",
	Long: `Run COMMAND in the running namespace NAME, with exec's stdin, stdout, stderr,
working directory and environment, and exit with its exit status, or 128+N if signal N ended it.
If COMMAND doesn't start, exec says why and exits 127 if it wasn't found and 126 if it couldn't be
run. If exec itself fails, as when NAME isn't running, it exits 125.

COMMAND runs in a process group of its own. SIGINT, SIGTERM, SIGHUP, SIGQUIT, SIGCONT and SIGWINCH
sent to exec go to that whole group, as a terminal's do, so timeout(1) ends a stopped command. If
exec ends before COMMAND does, as when it's killed with SIGKILL, the group is killed with SIGKILL,
even the processes in it that ignore SIGHUP. A process that leaves the group, as setsid(1) does,
keeps running until the namespace is deleted.

Flags after NAME belong to COMMAND, so -- is optional: a -- right after NAME is dropped.

Inside, NETWORK_NAMESPACE is NAME. With a route to Docker, DOCKER_HOST is the Docker API inside.`,
	DisableFlagsInUseLine: true,
	Example: `  network-namespace exec web -- npm run dev
  network-namespace exec web ls -la
  network-namespace exec web -- sh -c 'curl -s localhost:3000'`,
	Args: cobra.MinimumNArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		name, command := args[0], args[1:]
		if err := api.ValidateName(name); err != nil {
			return err
		}

		if len(command) > 0 && command[0] == "--" {
			command = command[1:]
		}

		if len(command) == 0 {
			return errors.New("give a command to run, as exec NAME -- COMMAND [ARG...]")
		}

		code, err := client.New(rootDir, name).Exec(cmd.Context(), command)

		if startErr, ok := errors.AsType[*client.StartError](err); ok {
			return &exitError{code: startErr.Code, err: err}
		}

		if err != nil {
			return err
		}

		return &exitError{code: code}
	},
}

func init() {
	rootCmd.AddCommand(execCmd)
	execCmd.Flags().SetInterspersed(false)
}
