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

	"github.com/orianna-ai/network-namespace/internal/control"
)

var createFlags specFlags

var createCmd = &cobra.Command{
	Use:   "create NAME [-f FILE] [--ingress RULE]... [--egress internet,host]",
	Short: "Create a network namespace",
	Long: `Create a network namespace, and print it as JSON. It runs in the background until it's deleted, and commands run in it with exec.

Ingress rules carry a host port to a port inside, as [[host_address:]host_port:]port. Nothing else reaches commands inside.

Egress decides what commands inside reach, and is nothing unless allowed:
  internet  public addresses, and the host's DNS resolvers
  host      the host's localhost: 127.0.0.1 inside reaches the host on any port nothing inside listens on, and the gateway address always does
Private and link-local addresses, like the pod network and the cloud's metadata server, are never reachable.`,
	Example: `  network-namespace create web --ingress 32001:3000 --egress internet
  network-namespace create web -f web.json`,
	Args: cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		name := args[0]
		if err := control.ValidateName(name); err != nil {
			return err
		}

		if _, err := control.NewClient(name).Get(); err == nil {
			return fmt.Errorf("a namespace called %s already exists", name)
		}

		spec, err := createFlags.spec(name)
		if err != nil {
			return err
		}

		if err := os.MkdirAll(control.Dir(), 0o700); err != nil {
			return err
		}

		logFile, err := os.Create(control.LogPath(name))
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

		serve := exec.Command(self, serveCommand, name, string(specJSON))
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

		client := control.NewClient(name)
		deadline := time.After(30 * time.Second)

		for {
			select {
			case <-exited:
				out, _ := os.ReadFile(control.LogPath(name))
				return fmt.Errorf("%s failed to start: %s", name, strings.TrimSpace(string(out)))
			case <-deadline:
				_ = serve.Process.Kill()
				return fmt.Errorf("%s didn't start within 30s; see %s", name, control.LogPath(name))
			case <-time.After(20 * time.Millisecond):
			}

			namespace, err := client.Get()
			if errors.Is(err, control.ErrNotRunning) {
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
	rootCmd.AddCommand(createCmd)
	createFlags.register(createCmd.Flags())
}
