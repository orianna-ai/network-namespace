package cmd

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"github.com/orianna-ai/network-namespace/internal/control"
)

var portName string

var portCmd = &cobra.Command{
	Use:   "port",
	Short: "Route the ports of a running namespace",
	Long:  "List the ports a running namespace's command listens on, and add or remove forwards, which carry a host port to a port inside, and reverses, which carry a port inside to a host port.",
}

func init() {
	rootCmd.AddCommand(portCmd)

	portCmd.PersistentFlags().StringVar(&portName, "name", "", "the namespace's name, as given to run --name")

	cobra.CheckErr(portCmd.MarkPersistentFlagRequired("name"))
}

// client calls the API of the namespace named `portName`.
func client() *control.Client {
	return control.NewClient(control.SocketPath(portName))
}

// forwardSpec is a forward as [[host_address:]host_port:]port.
type forwardSpec struct {
	hostAddress string
	hostPort    uint16
	port        uint16
}

// parseForward parses [[host_address:]host_port:]port. A lone port is forwarded from the same host
// port.
func parseForward(spec string) (forwardSpec, error) {
	parts := strings.Split(spec, ":")

	var ports []uint16

	for _, part := range parts[max(len(parts)-2, 0):] {
		port, err := strconv.ParseUint(part, 10, 16)
		if err != nil {
			return forwardSpec{}, fmt.Errorf("%q isn't [[host_address:]host_port:]port", spec)
		}

		ports = append(ports, uint16(port))
	}

	switch len(parts) {
	case 1:
		return forwardSpec{hostPort: ports[0], port: ports[0]}, nil
	case 2:
		return forwardSpec{hostPort: ports[0], port: ports[1]}, nil
	case 3:
		return forwardSpec{hostAddress: parts[0], hostPort: ports[0], port: ports[1]}, nil
	default:
		return forwardSpec{}, fmt.Errorf("%q isn't [[host_address:]host_port:]port", spec)
	}
}

// reverseSpec is a reverse as port[:host_port].
type reverseSpec struct {
	port     uint16
	hostPort uint16
}

// parseReverse parses port[:host_port]. A lone port reaches the same host port.
func parseReverse(spec string) (reverseSpec, error) {
	parts := strings.Split(spec, ":")
	if len(parts) > 2 {
		return reverseSpec{}, fmt.Errorf("%q isn't port[:host_port]", spec)
	}

	var ports []uint16

	for _, part := range parts {
		port, err := strconv.ParseUint(part, 10, 16)
		if err != nil || port == 0 {
			return reverseSpec{}, fmt.Errorf("%q isn't port[:host_port]", spec)
		}

		ports = append(ports, uint16(port))
	}

	return reverseSpec{port: ports[0], hostPort: ports[len(ports)-1]}, nil
}
