package main

import (
	"os"

	"github.com/orianna-ai/network-namespace/internal/netns"
)

// runHelper runs this program as a namespace's helper, and exits, if that's what it was started as.
func runHelper() {
	if len(os.Args) == 3 && os.Args[1] == netns.HelperCommand {
		os.Exit(netns.RunHelper(os.Args[2]))
	}
}
