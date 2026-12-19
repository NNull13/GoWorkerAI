package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"time"
)

type client struct {
	http *http.Client
}

func newClient(socket string) *client {
	dialer := &net.Dialer{Timeout: 3 * time.Second}
	return &client{http: &http.Client{
		Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return dialer.DialContext(ctx, "unix", socket)
		}},
		Timeout: 12 * time.Second,
	}}
}

func (c *client) call(ctx context.Context, method, path string, data, out any) error {
	var body io.Reader
	if data != nil {
		raw, err := json.Marshal(data)
		if err != nil {
			return err
		}
		body = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://local"+path, body)
	if err != nil {
		return err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	result, err := c.http.Do(req)
	if err != nil {
		if errors.Is(err, context.Canceled) {
			return err
		}
		return exitError{code: 5, message: fmt.Sprintf("daemon request failed: %v", err)}
	}
	defer result.Body.Close()
	decoder := json.NewDecoder(io.LimitReader(result.Body, 8<<20))
	if result.StatusCode != http.StatusOK {
		var failure struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		}
		if err := decoder.Decode(&failure); err != nil {
			return fmt.Errorf("daemon returned %s", result.Status)
		}
		code := 1
		switch result.StatusCode {
		case http.StatusBadRequest:
			code = 2
		case http.StatusNotFound:
			code = 3
		case http.StatusConflict:
			code = 4
		case http.StatusForbidden:
			code = 6
		}
		return exitError{code: code, message: failure.Code + ": " + failure.Message}
	}
	return decoder.Decode(out)
}
