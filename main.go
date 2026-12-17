//go:build linux

package main

import (
	"os"

	"github.com/orianna-ai/network-namespace/cmd"
	"github.com/orianna-ai/network-namespace/internal/netns"
)

// main runs the helper when it's started as one inside a namespace, and the command line otherwise.
func main() {
	if len(os.Args) == 3 && os.Args[1] == netns.HelperCommand {
		os.Exit(netns.RunHelper(os.Args[2]))
	}

	cmd.Execute()
}
