//go:build linux || darwin

package main

import (
	"github.com/orianna-ai/network-namespace/cmd"
)

// main runs the command line.
func main() {
	runHelper()

	cmd.Execute()
}
