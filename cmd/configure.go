package cmd

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"github.com/orianna-ai/network-namespace/internal/api"
	"github.com/orianna-ai/network-namespace/internal/client"
)

var configureFlags specFlags

var configureCmd = &cobra.Command{
	Use:   "configure NAME [-f FILE] [--inbound ROUTE]... [--outbound ROUTE]...",
	Short: "Create a network namespace, or change its routes",
	Long: `Create a network namespace, or change the routes of one that's running, and print it as JSON. A namespace runs in the background until it's deleted, and commands run in it with exec.

The routes given are all of the namespace's routes: configuring one that's running replaces its routes with them. Inbound routes that stay keep listening, with their connections, and keep the host port they picked. Outbound routes apply to new connections. A running namespace's subnet and MTU can't change.

Routes decide what reaches what, and nothing does without one.

An inbound route listens on a host port and carries connections to a port inside, as [[external_ip:]external_port:]internal_port. Host port 0 picks a free one.

An outbound route lets commands inside reach:
  internet            public addresses, and the host's DNS resolvers
  host                the host's localhost: 127.0.0.1 inside reaches the host on any port nothing inside listens on, and the gateway address always does
  docker:EXTERNAL_IP  the host's Docker daemon, at DOCKER_HOST inside; containers publish their ports on EXTERNAL_IP, and those ports reach localhost inside
internet and host can name one port: host:15432:5432 carries port 5432 inside to the host's 15432. Private and link-local addresses, like the pod network and the cloud's metadata server, are never reachable.`,
	Example: `  network-namespace configure web --inbound 32001:3000 --outbound internet
  network-namespace configure web --inbound 32001:3000 --outbound internet --outbound host:15432:5432
  network-namespace get web | jq '.spec.routes += [{"to_host": {}}]' | network-namespace configure web -f -`,
	Args: cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		name := args[0]
		if err := api.ValidateName(name); err != nil {
			return err
		}

		spec, err := configureFlags.spec(name)
		if err != nil {
			return err
		}

		c := client.New(namespacesDir, name)

		_, err = c.Get()
		if err == nil {
			namespace, err := c.Update(spec)
			if err != nil {
				return err
			}

			return printJSON(cmd.OutOrStdout(), namespace)
		}

		if !errors.Is(err, client.ErrNotRunning) {
			return err
		}

		if err := os.MkdirAll(namespacesDir, 0o700); err != nil {
			return err
		}

		logFile, err := os.Create(api.LogPath(namespacesDir, name))
		if err != nil {
			return err
		}
		defer logFile.Close()

		specJSON, err := json.Marshal(spec)
		if err != nil {
			return err
		}

		self, err := os.Executable()
		if err != nil {
			return err
		}

		serve := exec.Command(self, daemonCommand, name, string(specJSON))
		serve.Stdout, serve.Stderr = logFile, logFile
		serve.SysProcAttr = &syscall.SysProcAttr{Setsid: true}

		if err := serve.Start(); err != nil {
			return err
		}

		exited := make(chan struct{})
		go func() {
			_ = serve.Wait()
			close(exited)
		}()

		deadline := time.After(30 * time.Second)

		for {
			select {
			case <-exited:
				out, _ := os.ReadFile(api.LogPath(namespacesDir, name))
				return fmt.Errorf("%s failed to start: %s", name, strings.TrimSpace(string(out)))
			case <-deadline:
				_ = serve.Process.Kill()
				return fmt.Errorf("%s didn't start within 30s; see %s", name, api.LogPath(namespacesDir, name))
			case <-time.After(20 * time.Millisecond):
			}

			namespace, err := c.Get()
			if errors.Is(err, client.ErrNotRunning) {
				continue
			}

			if err != nil {
				return err
			}

			return printJSON(cmd.OutOrStdout(), namespace)
		}
	},
}

func init() {
	rootCmd.AddCommand(configureCmd)
	configureFlags.register(configureCmd.Flags())
}
