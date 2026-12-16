package tcpproxy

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
	f := NewInbound(noNamespace{})
	defer f.Close()

	first, err := f.Set([]api.FromHost{{ExternalIP: "127.0.0.1", InternalPort: 3000}})
	if err != nil {
		t.Fatal(err)
	}

	// The same ports again keep the external port the first was given.
	got, err := f.Set([]api.FromHost{{ExternalIP: "127.0.0.1", InternalPort: 3000}})
	if err != nil || len(got) != 1 || got[0] != first[0] {
		t.Fatalf("set again: %+v, %v; want %+v", got, err, first)
	}

	// Naming that external port with another internal port retargets it.
	retargeted := []api.FromHost{
		{ExternalIP: "127.0.0.1", ExternalPort: first[0].ExternalPort, InternalPort: 4000},
	}

	got, err = f.Set(retargeted)
	if err != nil || len(got) != 1 || got[0] != retargeted[0] {
		t.Fatalf("retarget: %+v, %v; want %+v", got, err, retargeted)
	}

	// A port that can't listen changes nothing: the retargeted one still listens.
	taken, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer taken.Close()

	takenPort := uint16(taken.Addr().(*net.TCPAddr).Port)
	if _, err := f.Set([]api.FromHost{
		{ExternalIP: "127.0.0.1", ExternalPort: takenPort, InternalPort: 1},
	}); err == nil {
		t.Fatal("set onto a taken port succeeded")
	}

	got, err = f.Set([]api.FromHost{{ExternalIP: "127.0.0.1", InternalPort: 4000}})
	if err != nil || got[0].ExternalPort != first[0].ExternalPort {
		t.Fatalf(
			"after a failed set: %+v, %v; want external port %d",
			got,
			err,
			first[0].ExternalPort,
		)
	}
}
