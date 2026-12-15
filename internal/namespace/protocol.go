package namespace

import (
	"encoding/json"
	"fmt"
	"os"

	"golang.org/x/sys/unix"
)

// The supervisor and the helper talk over a SOCK_SEQPACKET socket pair: each request and each
// response is one JSON message, and a response can carry one file descriptor.

type request struct {
	Op      string   `json:"op"`
	Port    uint16   `json:"port,omitempty"`
	Address string   `json:"address,omitempty"`
	Env     []string `json:"env,omitempty"`
}

type response struct {
	Error     string     `json:"error,omitempty"`
	Listeners []listener `json:"listeners,omitempty"`
}

type listener struct {
	Address string `json:"address"`
	Port    uint16 `json:"port"`
}

const (
	opTap       = "tap"
	opStart     = "start"
	opDial      = "dial"
	opListen    = "listen"
	opListeners = "listeners"
)

const maxMessage = 1 << 20

func send(fd int, message any, file *os.File) error {
	data, err := json.Marshal(message)
	if err != nil {
		return err
	}
	var rights []byte
	if file != nil {
		rights = unix.UnixRights(int(file.Fd()))
	}
	return unix.Sendmsg(fd, data, rights, nil, 0)
}

func receive(fd int, message any) (*os.File, error) {
	data := make([]byte, maxMessage)
	control := make([]byte, unix.CmsgSpace(4))
	n, controlLen, _, _, err := unix.Recvmsg(fd, data, control, unix.MSG_CMSG_CLOEXEC)
	if err != nil {
		return nil, err
	}
	if n == 0 {
		return nil, fmt.Errorf("the other side closed the connection")
	}

	var file *os.File
	if controlLen > 0 {
		messages, err := unix.ParseSocketControlMessage(control[:controlLen])
		if err != nil {
			return nil, err
		}
		for _, m := range messages {
			fds, err := unix.ParseUnixRights(&m)
			if err != nil {
				return nil, err
			}
			for _, passed := range fds {
				if file == nil {
					file = os.NewFile(uintptr(passed), "passed")
				} else {
					unix.Close(passed)
				}
			}
		}
	}

	if err := json.Unmarshal(data[:n], message); err != nil {
		if file != nil {
			file.Close()
		}
		return nil, err
	}
	return file, nil
}
