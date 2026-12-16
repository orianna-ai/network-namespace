//go:build linux

package netns

import "syscall"

// The daemon and the helper talk over a SOCK_SEQPACKET socket pair: each request and each
// response is one JSON message, which can carry file descriptors.

// request is a request from the daemon to the helper.
type request struct {
	// Op is what to do: one of the op constants.
	Op string `json:"op"`

	// Address is what to listen on.
	Address string `json:"address,omitempty"`

	// IPv6 asks for an IPv6 socket rather than an IPv4 one.
	IPv6 bool `json:"ipv6,omitempty"`

	// Command is the command to exec. The request carries the command's stdin, stdout and
	// stderr, and a socket the helper writes its exit to.
	Command []string `json:"command,omitempty"`

	// Env is the command's environment.
	Env []string `json:"env,omitempty"`

	// Dir is the command's working directory.
	Dir string `json:"dir,omitempty"`

	// Pid is the command whose process group to signal.
	Pid int `json:"pid,omitempty"`

	// Signal is the signal to send.
	Signal int `json:"signal,omitempty"`

	// Enable turns the localhost fallback on or off.
	Enable bool `json:"enable,omitempty"`
}

// response is the helper's answer to a request.
type response struct {
	// Error is why the request failed, if it did.
	Error string `json:"error,omitempty"`

	// Errno is the errno behind Error, if there is one.
	Errno syscall.Errno `json:"errno,omitempty"`

	// Listeners are the listening sockets inside.
	Listeners []listener `json:"listeners,omitempty"`

	// Pid is the pid of the command the helper started.
	Pid int `json:"pid,omitempty"`
}

// listener is a listening TCP socket inside.
type listener struct {
	// Address is the address it listens on.
	Address string `json:"address"`

	// Port is the port it listens on.
	Port uint16 `json:"port"`
}

// exit is what the helper writes to a command's exit socket when it exits.
type exit struct {
	// Code is the command's exit code, or 128 plus the signal that ended it.
	Code int `json:"code"`
}

const (
	opTap       = "tap"
	opExec      = "exec"
	opSignal    = "signal"
	opSocket    = "socket"
	opListen    = "listen"
	opListeners = "listeners"
	opFallback  = "fallback"
)
