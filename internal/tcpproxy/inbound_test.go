package tcpproxy

import (
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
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

// echoNamespace answers every connection with the port inside it was dialed on.
type echoNamespace struct{}

func (echoNamespace) Dial(port uint16) (net.Conn, error) {
	inside, outside := net.Pipe()

	go func() {
		_, _ = fmt.Fprint(inside, port)
		inside.Close()
	}()

	return outside, nil
}

func (echoNamespace) Listen(string) (net.Listener, error) { return nil, errors.New("no listen") }

// reaches returns the port inside that `address` on the host reaches, or why it doesn't.
func reaches(address string) string {
	conn, err := net.Dial("tcp", address)
	if err != nil {
		return err.Error()
	}
	defer conn.Close()

	reply, err := io.ReadAll(conn)
	if err != nil {
		return err.Error()
	}

	return string(reply)
}

// hostPort returns a port free on the host's loopback addresses.
func hostPort(t *testing.T) uint16 {
	t.Helper()

	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()

	return uint16(l.Addr().(*net.TCPAddr).Port)
}

func at(ip string, port uint16) string {
	return net.JoinHostPort(ip, strconv.Itoa(int(port)))
}

// Routes on the same host port at different addresses are separate routes.
func TestSetSamePortOnTwoAddresses(t *testing.T) {
	f := NewInbound(echoNamespace{})
	defer f.Close()

	port := hostPort(t)

	_, err := f.Set([]api.FromHost{
		{ExternalIP: "127.0.0.1", ExternalPort: port, InternalPort: 3000},
		{ExternalIP: "127.0.0.2", ExternalPort: port, InternalPort: 4000},
	})
	if err != nil {
		t.Fatal(err)
	}

	if got := reaches(at("127.0.0.1", port)); got != "3000" {
		t.Errorf("127.0.0.1:%d reaches %s, want 3000", port, got)
	}

	if got := reaches(at("127.0.0.2", port)); got != "4000" {
		t.Errorf("127.0.0.2:%d reaches %s, want 4000", port, got)
	}

	_, err = f.Set([]api.FromHost{
		{ExternalIP: "127.0.0.2", ExternalPort: port, InternalPort: 4000},
	})
	if err != nil {
		t.Fatal(err)
	}

	if got := reaches(at("127.0.0.1", port)); got == "3000" || got == "4000" {
		t.Errorf("127.0.0.1:%d still reaches %s after its route was removed", port, got)
	}

	if got := reaches(at("127.0.0.2", port)); got != "4000" {
		t.Errorf("127.0.0.2:%d reaches %s, want 4000", port, got)
	}
}

// A set that fails leaves a port it would have moved to another address where it was.
func TestFailedSetKeepsMovedPort(t *testing.T) {
	f := NewInbound(echoNamespace{})
	defer f.Close()

	port := hostPort(t)
	before := []api.FromHost{{ExternalIP: "127.0.0.1", ExternalPort: port, InternalPort: 3000}}

	if _, err := f.Set(before); err != nil {
		t.Fatal(err)
	}

	taken, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer taken.Close()

	takenPort := uint16(taken.Addr().(*net.TCPAddr).Port)

	// The route on the taken port fails before the move closes anything.
	if _, err := f.Set([]api.FromHost{
		{ExternalIP: "0.0.0.0", ExternalPort: port, InternalPort: 3000},
		{ExternalIP: "127.0.0.1", ExternalPort: takenPort, InternalPort: 4000},
	}); err == nil {
		t.Fatal("set onto a taken port succeeded")
	}

	if got := reaches(at("127.0.0.1", port)); got != "3000" {
		t.Errorf("after a failed set, 127.0.0.1:%d reaches %s, want 3000", port, got)
	}

	// The move itself fails, as 127.0.0.2 has the port, and the port goes back where it was.
	other, err := net.Listen("tcp", at("127.0.0.2", port))
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()

	if _, err := f.Set([]api.FromHost{
		{ExternalIP: "0.0.0.0", ExternalPort: port, InternalPort: 3000},
	}); err == nil {
		t.Fatal("moving onto a taken port succeeded")
	}

	if got := reaches(at("127.0.0.1", port)); got != "3000" {
		t.Errorf("after a failed move, 127.0.0.1:%d reaches %s, want 3000", port, got)
	}

	other.Close()

	// With the port free, the move succeeds.
	got, err := f.Set([]api.FromHost{
		{ExternalIP: "0.0.0.0", ExternalPort: port, InternalPort: 3000},
	})
	if err != nil || len(got) != 1 || got[0].ExternalIP != "0.0.0.0" {
		t.Fatalf("move: %+v, %v", got, err)
	}

	if got := reaches(at("127.0.0.1", port)); got != "3000" {
		t.Errorf("after the move, 127.0.0.1:%d reaches %s, want 3000", port, got)
	}
}
