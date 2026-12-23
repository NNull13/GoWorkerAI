package cli

import (
	"context"
	"errors"
	"net/http"

	"github.com/NNull13/GoWorkerAI/v2/client"
)

// ExitError carries an explicit process exit code for CLI failures.
type ExitError struct {
	Code    int
	Message string
}

func (e ExitError) Error() string { return e.Message }
func (e ExitError) ExitCode() int { return e.Code }

type exitCoder interface {
	ExitCode() int
}

func usage(message string) error { return ExitError{Code: 2, Message: message} }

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
