//go:build linux || darwin

package client

// StartError is why a command exec was given didn't start.
type StartError struct {
	// Code is what exec exits with: 127 if the command wasn't found, 126 if it couldn't be run,
	// and 125 otherwise.
	Code int

	// Message says why the command didn't start.
	Message string
}

// Error says why the command didn't start.
func (e *StartError) Error() string { return e.Message }
