//go:build linux || darwin

package main

import (
	"github.com/orianna-ai/network-namespace/cmd"
)

// main runs the helper when it's started as one inside a namespace, and the command line otherwise.
func main() {
	runHelper()

	cmd.Execute()
}
