package api

import "syscall"

// The exit codes of exec when its command doesn't run, as env and docker run use them, and of wait
// when it times out.
const (
	// ExitTimeout is what wait exits with when its conditions don't all hold within its timeout.
	ExitTimeout = 1

	// ExitFailure is what exec exits with when it fails itself, as when the namespace isn't
	// running, and what the other commands exit with on an error.
	ExitFailure = 125

	// ExitCannotRun is what exec exits with when its command was found but couldn't be run.
	ExitCannotRun = 126

	// ExitNotFound is what exec exits with when its command wasn't found.
	ExitNotFound = 127
)

// SignalExit is the exit code of a command that the signal `sig` ended, 128 plus its number, as a
// shell reports it.
func SignalExit(sig syscall.Signal) int {
	return 128 + int(sig)
}
