package netns

import "syscall"

// The daemon and the helper talk over a SOCK_SEQPACKET socket pair: each request and each
// response is one JSON message, which can carry file descriptors.

type request struct {
	Op string `json:"op"`

	// Port and Address are what to dial or listen on.
	Port    uint16 `json:"port,omitempty"`
	Address string `json:"address,omitempty"`

	// Command, Env and Dir are what to exec. The request carries the command's stdin, stdout and
	// stderr, and a socket the helper writes its exit to.
	Command []string `json:"command,omitempty"`
	Env     []string `json:"env,omitempty"`
	Dir     string   `json:"dir,omitempty"`

	// Pid and Signal are which process group to signal, and with what.
	Pid    int `json:"pid,omitempty"`
	Signal int `json:"signal,omitempty"`

	// Enable turns the localhost fallback on or off.
	Enable bool `json:"enable,omitempty"`
}

type response struct {
	Error string `json:"error,omitempty"`

	// Errno is the errno behind Error, if there is one.
	Errno     syscall.Errno `json:"errno,omitempty"`
	Listeners []listener    `json:"listeners,omitempty"`
	Pid       int           `json:"pid,omitempty"`
}

type listener struct {
	Address string `json:"address"`
	Port    uint16 `json:"port"`
}

// exit is what the helper writes to a command's exit socket when it exits.
type exit struct {
	Code int `json:"code"`
}

const (
	opTap       = "tap"
	opExec      = "exec"
	opSignal    = "signal"
	opDial      = "dial"
	opListen    = "listen"
	opListeners = "listeners"
	opFallback  = "fallback"
)
