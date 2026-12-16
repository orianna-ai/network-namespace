package main

import "github.com/orianna-ai/network-namespace/cmd"

// main runs the command line. A namespace on macOS has no helper to run.
func main() {
	cmd.Execute()
}
