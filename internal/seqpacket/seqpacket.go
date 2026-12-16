//go:build linux

// Package seqpacket sends JSON messages, each with any file descriptors it carries, over Unix
// SOCK_SEQPACKET sockets.
package seqpacket

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"

	"golang.org/x/sys/unix"
)

const (
	// maxMessage is the largest message, in bytes, that Send and SendUnix send.
	maxMessage = 1 << 20

	// maxFiles is the most files a received message can carry.
	maxFiles = 8
)

// ErrClosed is returned when the other side has closed the socket.
var ErrClosed = errors.New("the other side closed the connection")

// Send sends `message` as JSON on `fd`, with `files`.
func Send(fd int, message any, files ...*os.File) error {
	data, rights, err := encode(message, files)
	if err != nil {
		return err
	}

	return unix.Sendmsg(fd, data, rights, nil, 0)
}

// Receive receives one message on `fd` into `message`, and returns the files it carried.
func Receive(fd int, message any) ([]*os.File, error) {
	return receive(fd, message)
}

// SendUnix sends `message` as JSON on `conn`, with `files`.
func SendUnix(conn *net.UnixConn, message any, files ...*os.File) error {
	data, rights, err := encode(message, files)
	if err != nil {
		return err
	}

	_, _, err = conn.WriteMsgUnix(data, rights, nil)

	return err
}

// ReceiveUnix receives one message on `conn` into `message`, and returns the files it carried. It
// waits for the message as reads on `conn` do, so its read deadline applies.
func ReceiveUnix(conn *net.UnixConn, message any) ([]*os.File, error) {
	raw, err := conn.SyscallConn()
	if err != nil {
		return nil, err
	}

	var (
		files      []*os.File
		receiveErr error
	)

	err = raw.Read(func(fd uintptr) bool {
		files, receiveErr = receive(int(fd), message)
		return !errors.Is(receiveErr, unix.EAGAIN)
	})
	if err != nil {
		return nil, err
	}

	return files, receiveErr
}

// receive receives one message on `fd` into `message`, and returns the files it carried. It peeks
// at the message's size first, so that a receive waiting for a message holds no buffer.
func receive(fd int, message any) ([]*os.File, error) {
	size, _, err := unix.Recvfrom(fd, nil, unix.MSG_PEEK|unix.MSG_TRUNC)
	if err != nil {
		return nil, err
	}

	data := make([]byte, size)
	control := make([]byte, unix.CmsgSpace(4*maxFiles))

	n, controlLen, flags, _, err := unix.Recvmsg(fd, data, control, unix.MSG_CMSG_CLOEXEC)
	if err != nil {
		return nil, err
	}

	return decode(data[:n], control[:controlLen], flags, message)
}

// CloseFiles closes `files`.
func CloseFiles(files []*os.File) {
	for _, file := range files {
		file.Close()
	}
}

// encode marshals `message`, and puts `files` in a control message.
func encode(message any, files []*os.File) (data, rights []byte, err error) {
	data, err = json.Marshal(message)
	if err != nil {
		return nil, nil, err
	}

	if len(data) > maxMessage {
		return nil, nil, fmt.Errorf(
			"a %d-byte message is over the %d-byte limit",
			len(data),
			maxMessage,
		)
	}

	if len(files) > 0 {
		fds := make([]int, len(files))
		for i, file := range files {
			fds[i] = int(file.Fd())
		}

		rights = unix.UnixRights(fds...)
	}

	return data, rights, nil
}

// decode unmarshals a received message into `message`, and returns the files its control message
// carried. It closes them if the message is empty, cut short or not JSON.
func decode(data, control []byte, flags int, message any) ([]*os.File, error) {
	files, err := parseRights(control)
	if err != nil {
		return nil, err
	}

	switch {
	case flags&(unix.MSG_TRUNC|unix.MSG_CTRUNC) != 0:
		err = errors.New("a message was too big to receive whole")
	case len(data) == 0:
		err = ErrClosed
	default:
		err = json.Unmarshal(data, message)
	}

	if err != nil {
		CloseFiles(files)
		return nil, err
	}

	return files, nil
}

// parseRights returns the files a received control message carried.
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
			CloseFiles(files)
			return nil, err
		}

		for _, passed := range fds {
			unix.CloseOnExec(passed)
			files = append(files, os.NewFile(uintptr(passed), "passed"))
		}
	}

	return files, nil
}
