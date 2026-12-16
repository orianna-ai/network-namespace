package main

import (
	"os"

	"github.com/orianna-ai/network-namespace/cmd"
	"github.com/orianna-ai/network-namespace/internal/netns"
)

func main() {
	if len(os.Args) == 3 && os.Args[1] == netns.HelperCommand {
		os.Exit(netns.RunHelper(os.Args[2]))
	}

	cmd.Execute()
}
