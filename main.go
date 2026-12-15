package main

import (
	"os"

	"github.com/orianna-ai/network-namespace/cmd"
	"github.com/orianna-ai/network-namespace/internal/namespace"
)

func main() {
	if len(os.Args) == 3 && os.Args[1] == namespace.HelperCommand {
		os.Exit(namespace.RunHelper(os.Args[2]))
	}
	cmd.Execute()
}
