package cli

import (
	"context"
	"errors"
	"io/fs"
	"net/http"
	"strings"
	"syscall"

	"github.com/NNull13/GoWorkerAI/v2/client"
)

// ExitError carries an explicit process exit code for CLI failures.
type ExitError struct {
	Code    int
	Message string
}

func (e ExitError) Error() string { return e.Message }

// ExitCode is the exit status of the process.
func (e ExitError) ExitCode() int { return e.Code }

type exitCoder interface {
	ExitCode() int
}

func usage(message string) error { return ExitError{Code: 2, Message: message} }

// invalidFileError is a configuration file that the command cannot use. The command
// itself was right, so its usage line is not printed.
type invalidFileError struct{ error }

func (invalidFileError) ExitCode() int   { return 2 }
func (e invalidFileError) Unwrap() error { return e.error }

// hinted is a failure printed with its own text that still wraps the error
// behind it, so ExitStatus, errors.Is and errors.As see the original.
type hinted struct {
	text string
	err  error
}

func (e hinted) Error() string { return e.text }
func (e hinted) Unwrap() error { return e.err }

// ErrorText is what the CLI prints for err. A daemon error whose message
// already starts with its code is printed without the code in front, so the
// code does not appear twice. The error itself does not change.
func ErrorText(err error) string {
	var api *client.APIError
	if errors.As(err, &api) && err.Error() == api.Error() && strings.HasPrefix(api.Message, api.Code+" ") {
		return api.Message
	}
	return err.Error()
}

// DaemonDown explains a failed request when no daemon listens on the socket of
// stateDir: its file is missing or refuses the connection. It says which
// command starts the daemon. Any other error is returned as it is.
func DaemonDown(err error, stateDir string) error {
	var transport *client.TransportError
	if !errors.As(err, &transport) || !isSocketDown(err) {
		return err
	}
	if dir, defaultErr := client.DefaultStateDir(); defaultErr == nil && dir == stateDir {
		return hinted{"the daemon is not running; start it with: goworker serve", err}
	}
	return hinted{"the daemon is not running for the state directory " + stateDir + "; start it with: goworker --state-dir " + ShellQuote(stateDir) + " serve", err}
}

// isSocketDown reports whether err says that the socket file is missing or
// refuses the connection.
func isSocketDown(err error) bool {
	return errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ECONNREFUSED)
}

// ExitStatus maps an error returned by any CLI command to a process exit code.
func ExitStatus(err error) int {
	var coded exitCoder
	if errors.As(err, &coded) {
		return coded.ExitCode()
	}
	if errors.Is(err, context.Canceled) {
		return 1
	}
	if errors.Is(err, client.ErrRequestTooLarge) {
		return 2
	}
	var transport *client.TransportError
	if errors.As(err, &transport) {
		return 5
	}
	var api *client.APIError
	if errors.As(err, &api) {
		switch api.StatusCode {
		case http.StatusBadRequest:
			return 2
		case http.StatusNotFound:
			return 3
		case http.StatusConflict, http.StatusTooManyRequests:
			return 4
		case http.StatusUnauthorized, http.StatusForbidden:
			return 6
		}
	}
	return 1
}
