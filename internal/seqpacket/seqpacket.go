// Package seqpacket sends JSON messages, each with any file descriptors it carries, over Unix
// SOCK_SEQPACKET sockets.
package seqpacket

import (
	"encoding/json"
	"errors"
	"net"
	"os"

	"golang.org/x/sys/unix"
)

const (
	maxMessage = 1 << 20
	maxFiles   = 8
)

// ErrClosed is returned when the other side has closed the socket.
var ErrClosed = errors.New("the other side closed the connection")

// Send sends `message` as JSON on `fd`, with `files`.
func Send(fd int, message any, files ...*os.File) error {
	data, err := json.Marshal(message)
	if err != nil {
		return err
	}

	var rights []byte

	if len(files) > 0 {
		fds := make([]int, len(files))
		for i, file := range files {
			fds[i] = int(file.Fd())
		}

		rights = unix.UnixRights(fds...)
	}

	return unix.Sendmsg(fd, data, rights, nil, 0)
}

// Receive receives one message on `fd` into `message`, and returns the files it carried.
func Receive(fd int, message any) ([]*os.File, error) {
	data := make([]byte, maxMessage)
	control := make([]byte, unix.CmsgSpace(4*maxFiles))

	n, controlLen, _, _, err := unix.Recvmsg(fd, data, control, unix.MSG_CMSG_CLOEXEC)
	if err != nil {
		return nil, err
	}

	files, err := parseRights(control[:controlLen])
	if err != nil {
		return nil, err
	}

	if n == 0 {
		Close(files)
		return nil, ErrClosed
	}

	if err := json.Unmarshal(data[:n], message); err != nil {
		Close(files)
		return nil, err
	}

	return files, nil
}

// Close closes `files`.
func Close(files []*os.File) {
	for _, file := range files {
		file.Close()
	}
}

// SendUnix sends `message` as JSON on `conn`, with `files`.
func SendUnix(conn *net.UnixConn, message any, files ...*os.File) error {
	data, err := json.Marshal(message)
	if err != nil {
		return err
	}

	var rights []byte

	if len(files) > 0 {
		fds := make([]int, len(files))
		for i, file := range files {
			fds[i] = int(file.Fd())
		}

		rights = unix.UnixRights(fds...)
	}

	_, _, err = conn.WriteMsgUnix(data, rights, nil)

	return err
}

// ReceiveUnix receives one message on `conn` into `message`, and returns the files it carried.
func ReceiveUnix(conn *net.UnixConn, message any) ([]*os.File, error) {
	data := make([]byte, maxMessage)
	control := make([]byte, unix.CmsgSpace(4*maxFiles))

	n, controlLen, _, _, err := conn.ReadMsgUnix(data, control)
	if err != nil {
		return nil, err
	}

	files, err := parseRights(control[:controlLen])
	if err != nil {
		return nil, err
	}

	if n == 0 {
		Close(files)
		return nil, ErrClosed
	}

	if err := json.Unmarshal(data[:n], message); err != nil {
		Close(files)
		return nil, err
	}

	return files, nil
}

func parseRights(control []byte) ([]*os.File, error) {
	if len(control) == 0 {
		return nil, nil
	}

	messages, err := unix.ParseSocketControlMessage(control)
	if err != nil {
		return nil, err
	}

	var files []*os.File

	for _, m := range messages {
		fds, err := unix.ParseUnixRights(&m)
		if err != nil {
			Close(files)
			return nil, err
		}

		for _, passed := range fds {
			unix.CloseOnExec(passed)
			files = append(files, os.NewFile(uintptr(passed), "passed"))
		}
	}

	return files, nil
}
