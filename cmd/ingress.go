package cmd

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"github.com/orianna-ai/network-namespace/internal/control"
)

var ingressName string

var ingressCmd = &cobra.Command{
	Use:   "ingress",
	Short: "Manage the ingress of a running namespace",
	Long:  "List, add and remove a running namespace's ingress rules, each of which carries a host port to a port inside.",
}

func init() {
	rootCmd.AddCommand(ingressCmd)

	ingressCmd.PersistentFlags().StringVar(&ingressName, "name", "", "the namespace's name, as given to run --name")

	cobra.CheckErr(ingressCmd.MarkPersistentFlagRequired("name"))
}

// client calls the API of the namespace named `ingressName`.
func client() *control.Client {
	return control.NewClient(control.SocketPath(ingressName))
}

// parseIngress parses an ingress rule, [[host_address:]host_port:]port. A lone port is carried from
// the same host port.
func parseIngress(spec string) (control.IngressRequest, error) {
	invalid := fmt.Errorf("%q isn't [[host_address:]host_port:]port", spec)

	parts := strings.Split(spec, ":")
	if len(parts) > 3 {
		return control.IngressRequest{}, invalid
	}

	var ports []uint16

	for _, part := range parts[max(len(parts)-2, 0):] {
		port, err := strconv.ParseUint(part, 10, 16)
		if err != nil {
			return control.IngressRequest{}, invalid
		}

		ports = append(ports, uint16(port))
	}

	request := control.IngressRequest{HostPort: ports[0], Port: ports[len(ports)-1]}
	if len(parts) == 3 {
		request.HostAddress = parts[0]
	}

	if request.Port == 0 {
		return control.IngressRequest{}, invalid
	}

	return request, nil
}
