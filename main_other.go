//go:build !linux && !darwin

package main

import (
	"fmt"
	"os"
)

// main says that network-namespace needs Linux, as it's built on Linux's namespaces.
func main() {
	fmt.Fprintln(os.Stderr, "network-namespace runs on Linux")
	os.Exit(1)
}
