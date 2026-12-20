package main

import (
	"context"
	"errors"
	"net/http"

	"github.com/NNull13/GoWorkerAI/client"
)

func exitStatus(err error) int {
	var result exitError
	if errors.As(err, &result) {
		return result.code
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
		case http.StatusConflict:
			return 4
		case http.StatusUnauthorized, http.StatusForbidden:
			return 6
		}
	}
	return 1
}
