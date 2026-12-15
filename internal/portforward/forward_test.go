package portforward

import (
	"errors"
	"net"
	"testing"

	"github.com/orianna-ai/network-namespace/internal/api"
)

type noNamespace struct{}

func (noNamespace) Dial(uint16) (net.Conn, error)       { return nil, errors.New("no namespace") }
func (noNamespace) Listen(string) (net.Listener, error) { return nil, errors.New("no namespace") }

func TestSetKeepsAndRetargets(t *testing.T) {
	f := NewForwarder(noNamespace{})
	defer f.Close()

	if err := f.Set([]api.IngressRule{{HostAddress: "127.0.0.1", Port: 3000}}); err != nil {
		t.Fatal(err)
	}
	first := f.List()

	// The same rules again keep the host port the first rule was given.
	if err := f.Set([]api.IngressRule{{HostAddress: "127.0.0.1", Port: 3000}}); err != nil {
		t.Fatal(err)
	}
	if got := f.List(); len(got) != 1 || got[0] != first[0] {
		t.Fatalf("set again: %+v, want %+v", got, first)
	}

	// Naming that host port with another port inside retargets it.
	if err := f.Set([]api.IngressRule{{HostAddress: "127.0.0.1", HostPort: first[0].HostPort, Port: 4000}}); err != nil {
		t.Fatal(err)
	}
	if got := f.List(); len(got) != 1 || got[0].HostPort != first[0].HostPort || got[0].Port != 4000 {
		t.Fatalf("retarget: %+v, want host port %d to 4000", got, first[0].HostPort)
	}

	// A rule that can't listen changes nothing.
	taken, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer taken.Close()
	bad := []api.IngressRule{{HostAddress: "127.0.0.1", HostPort: uint16(taken.Addr().(*net.TCPAddr).Port), Port: 1}}
	if err := f.Set(bad); err == nil {
		t.Fatal("set onto a taken port succeeded")
	}
	if got := f.List(); len(got) != 1 || got[0].Port != 4000 {
		t.Fatalf("after a failed set: %+v, want it unchanged", got)
	}

	if err := f.Set(nil); err != nil || len(f.List()) != 0 {
		t.Fatalf("set nil: %v, %+v", err, f.List())
	}
}
