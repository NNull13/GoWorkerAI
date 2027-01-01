// Package client calls the GoWorkerAI daemon over its local Unix control socket.
package client

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const (
	// MaxPublishConfigBytes limits a configuration publication request body.
	MaxPublishConfigBytes = 2 << 20
	// MaxSubmitTaskBytes limits a task submission request body.
	MaxSubmitTaskBytes = 128 << 10
	// MaxDecideApprovalBytes limits an approval decision request body.
	MaxDecideApprovalBytes = 96 << 10
	// MaxTriggerPasswordBytes limits a request body with the password of a mailbox.
	MaxTriggerPasswordBytes = 4 << 10
	// MaxStartTriggerBytes limits a request body that chooses an item.
	MaxStartTriggerBytes = 4 << 10
	// MaxTryToolBytes limits a request body with the definition of a tool.
	MaxTryToolBytes = 128 << 10
	// MaxFunctionBytes limits a request body with a tool made of code.
	MaxFunctionBytes = 1 << 20
	// MaxSecretBytes limits a request body with the value of a secret.
	MaxSecretBytes = 16 << 10
	// MaxTryTriggerBytes limits a request body with the definition of a trigger.
	MaxTryTriggerBytes = 512 << 10
	// MaxPruneRequestBytes limits a storage prune request body.
	MaxPruneRequestBytes = 4 << 10
	// MaxResponseBytes limits the response body the client will read.
	MaxResponseBytes = 8 << 20
)

var (
	// ErrInvalidID indicates an empty task or approval ID.
	ErrInvalidID = errors.New("resource ID is empty")
	// ErrRequestTooLarge indicates a JSON request that exceeds the daemon's limit.
	ErrRequestTooLarge = errors.New("request exceeds the daemon's size limit")
	// ErrResponseTooLarge indicates a response body larger than 8 MiB.
	ErrResponseTooLarge = errors.New("response exceeds the client's size limit")
	// ErrNotOffered reports a request that the running daemon does not know, as
	// when it is older than this client.
	ErrNotOffered = errors.New("the running daemon does not offer this request")
)

// Client calls the daemon at one Unix socket. It is safe for concurrent use.
// Create a Client with New and reuse it across requests.
type Client struct {
	http      *http.Client
	tokenPath string
}

// New creates a client for socketPath, typically STATE_DIR/hub.sock.
// It connects on the first request. Most requests time out after 12 seconds.
// Callers can use a context for cancellation or an earlier deadline.
//
// Every request carries the operator token that the daemon keeps next to the
// socket (see OperatorTokenPath). The client reads the file on each request, so
// a restarted daemon's new token is picked up. When the file does not exist the
// request is sent without a token and the daemon refuses it with
// OPERATOR_TOKEN_REQUIRED.
func New(socketPath string) *Client {
	return NewWithTokenFile(socketPath, OperatorTokenPath(filepath.Dir(socketPath)))
}

// NewWithTokenFile is New with the credential in tokenPath, such as the file
// of a scoped token. It never falls back to the operator token.
func NewWithTokenFile(socketPath, tokenPath string) *Client {
	dialer := &net.Dialer{Timeout: 3 * time.Second}
	return &Client{tokenPath: tokenPath, http: &http.Client{
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return dialer.DialContext(ctx, "unix", socketPath)
			},
		},
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
		Timeout: 12 * time.Second,
	}}
}

// CloseIdleConnections closes idle connections belonging to this client.
func (c *Client) CloseIdleConnections() {
	c.http.CloseIdleConnections()
}

// APIError is a structured error response from the daemon.
type APIError struct {
	Changes    []string
	Stops      []string
	StatusCode int
	Code       string
	Message    string
}

func (e *APIError) Error() string {
	return e.Code + ": " + e.Message
}

// Is matches another APIError by its nonzero status and nonempty code.
// Specify either or both on the target. The message is for display.
func (e *APIError) Is(target error) bool {
	want, ok := target.(*APIError)
	return ok && want != nil && (want.StatusCode != 0 || want.Code != "") &&
		(want.StatusCode == 0 || e.StatusCode == want.StatusCode) &&
		(want.Code == "" || e.Code == want.Code)
}

// TransportError reports a failure to obtain a response from the daemon.
// Its cause may be inspected with errors.Is or errors.As.
type TransportError struct {
	Err error
}

func (e *TransportError) Error() string {
	return "daemon request failed: " + e.Err.Error()
}

func (e *TransportError) Unwrap() error {
	return e.Err
}

// call sends one request. When the daemon refuses the operator credential, as
// happens while it restarts with a new one, it re-reads the credential and
// tries once more: the refusal happens before any handler runs, so the retry
// cannot repeat an action.
func call[T any](ctx context.Context, c *Client, method, path string, data any, requestLimit int) (T, error) {
	out, err := callOnce[T](ctx, c, method, path, data, requestLimit)
	var apiErr *APIError
	if err == nil || !errors.As(err, &apiErr) || apiErr.StatusCode != http.StatusUnauthorized {
		return out, err
	}
	select {
	case <-ctx.Done():
		return out, err
	case <-time.After(operatorRetryDelay):
	}
	return callOnce[T](ctx, c, method, path, data, requestLimit)
}

// operatorRetryDelay gives a restarting daemon time to write its new
// operator credential.
var operatorRetryDelay = 500 * time.Millisecond

func callOnce[T any](ctx context.Context, c *Client, method, path string, data any, requestLimit int) (T, error) {
	var out T
	var body io.Reader
	if data != nil {
		raw, err := json.Marshal(data)
		if err != nil {
			return out, fmt.Errorf("encode daemon request: %w", err)
		}
		if len(raw) > requestLimit {
			return out, fmt.Errorf("%w (%d bytes)", ErrRequestTooLarge, requestLimit)
		}
		body = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://local"+path, body)
	if err != nil {
		return out, fmt.Errorf("create daemon request: %w", err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	token, err := c.operatorToken()
	if err != nil {
		return out, err
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	res, err := c.http.Do(req)
	if err != nil {
		return out, &TransportError{Err: err}
	}
	defer res.Body.Close()
	if res.ContentLength > MaxResponseBytes {
		return out, ErrResponseTooLarge
	}
	raw, err := io.ReadAll(io.LimitReader(res.Body, MaxResponseBytes+1))
	if err != nil {
		return out, fmt.Errorf("read daemon response: %w", err)
	}
	if len(raw) > MaxResponseBytes {
		return out, ErrResponseTooLarge
	}
	if res.StatusCode != http.StatusOK {
		var problem ErrorResponse
		if err := json.Unmarshal(raw, &problem); err != nil || problem.Code == "" {
			if res.StatusCode == http.StatusNotFound || res.StatusCode == http.StatusMethodNotAllowed {
				return out, fmt.Errorf("%w: it returned %s", ErrNotOffered, res.Status)
			}
			return out, fmt.Errorf("daemon returned %s", res.Status)
		}
		return out, &APIError{StatusCode: res.StatusCode, Code: problem.Code, Message: problem.Message, Changes: problem.Changes, Stops: problem.Stops}
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		var zero T
		return zero, fmt.Errorf("decode daemon response: %w", err)
	}
	return out, nil
}

// operatorToken reads the client's token file. A missing file yields an
// empty token so the daemon, not the client, reports the refusal.
func (c *Client) operatorToken() (string, error) {
	raw, err := os.ReadFile(c.tokenPath)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("read operator token: %w", err)
	}
	return strings.TrimSpace(string(raw)), nil
}

func resourcePath(resource, id string) (string, error) {
	if id == "" {
		return "", ErrInvalidID
	}
	segment := url.PathEscape(id)
	// Escape dot segments so ServeMux treats them as IDs rather than redirects.
	switch segment {
	case ".":
		segment = "%2E"
	case "..":
		segment = "%2E%2E"
	}
	return "/" + resource + "/" + segment, nil
}
