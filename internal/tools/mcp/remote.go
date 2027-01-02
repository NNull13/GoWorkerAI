package mcp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"strings"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/tools"
)

// ErrSignIn reports that a remote server refused the credential, or wants one.
var ErrSignIn = errors.New("the server does not accept the credential")

// maxReason bounds what an error repeats of the answer of a server.
const maxReason = 200

// remote talks to a server over streamable HTTP: a request for each message,
// answered with JSON or with a stream of events.
type remote struct {
	http             *http.Client
	url, credential  string
	session, version string
	id               int
}

func newRemote(url, credential string) *remote {
	return &remote{url: url, credential: credential, http: &http.Client{
		// A redirect would take the credential to an address that nobody chose.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

// stop ends the session. A server that cannot do it forgets the session in time.
func (r *remote) stop() {
	if r.session == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	req, err := r.request(ctx, http.MethodDelete, nil)
	if err != nil {
		return
	}
	if resp, err := r.http.Do(req); err == nil {
		_ = resp.Body.Close()
	}
}

func (r *remote) wait() { r.http.CloseIdleConnections() }

func (r *remote) notify(ctx context.Context, method string) error {
	resp, err := r.post(ctx, map[string]any{"jsonrpc": "2.0", "method": method})
	if err != nil {
		return err
	}
	return resp.Body.Close()
}

func (r *remote) call(ctx context.Context, method string, params, result any) error {
	r.id++
	resp, err := r.post(ctx, map[string]any{"jsonrpc": "2.0", "id": r.id, "method": method, "params": params})
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if session := resp.Header.Get("Mcp-Session-Id"); session != "" {
		r.session = session
	}
	kind, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	var answer response
	if kind == "text/event-stream" {
		answer, err = readEvents(resp.Body, r.id)
	} else {
		err = json.NewDecoder(io.LimitReader(resp.Body, maxResponseLine)).Decode(&answer)
		if err == nil && !answer.answers(r.id) {
			err = errors.New("it answers another request")
		}
	}
	if err != nil {
		return fmt.Errorf("%w: %w", errNoAnswer, err)
	}
	if err = answer.decode(result); err != nil || method != "initialize" {
		return err
	}
	var chosen struct {
		ProtocolVersion string `json:"protocolVersion"`
	}
	if json.Unmarshal(answer.Result, &chosen) == nil {
		r.version = chosen.ProtocolVersion
	}
	return nil
}

func (r *remote) request(ctx context.Context, method string, body io.Reader) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, method, r.url, body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	if r.credential != "" {
		req.Header.Set("Authorization", "Bearer "+r.credential)
	}
	if r.session != "" {
		req.Header.Set("Mcp-Session-Id", r.session)
	}
	if r.version != "" {
		req.Header.Set("MCP-Protocol-Version", r.version)
	}
	return req, nil
}

func (r *remote) post(ctx context.Context, message any) (*http.Response, error) {
	data, err := json.Marshal(message)
	if err != nil {
		return nil, err
	}
	req, err := r.request(ctx, http.MethodPost, bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	resp, reached, err := tools.Send(r.http, req)
	if err != nil && reached {
		return nil, fmt.Errorf("%w: %w", errNoAnswer, err)
	}
	if err != nil {
		return nil, fmt.Errorf("reach the MCP server: %w", err)
	}
	if resp.StatusCode/100 == 2 {
		return resp, nil
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return nil, ErrSignIn
	}
	reason, err := tools.ReadReply(resp)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", errNoAnswer, err)
	}
	return nil, fmt.Errorf("the MCP server answered %s: %s", resp.Status, strings.Join(strings.Fields(string(reason[:min(len(reason), maxReason)])), " "))
}

// readEvents returns the message of the stream that answers id.
func readEvents(body io.Reader, id int) (response, error) {
	reader := bufio.NewReader(io.LimitReader(body, maxResponseLine))
	var data strings.Builder
	for {
		line, err := readLine(reader)
		text := strings.TrimRight(string(line), "\r\n")
		if value, ok := strings.CutPrefix(text, "data:"); ok {
			data.WriteString(strings.TrimPrefix(value, " "))
			data.WriteByte('\n')
		}
		if text == "" || err != nil {
			var v response
			if json.Unmarshal([]byte(data.String()), &v) == nil && v.answers(id) {
				return v, nil
			}
			data.Reset()
		}
		if err != nil {
			return response{}, err
		}
	}
}
