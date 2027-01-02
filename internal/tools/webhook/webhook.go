// Package webhook sends what the agents say to the address of another program,
// such as a chat or an automation. The agents never get the address.
package webhook

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/NNull13/GoWorkerAI/v2/internal/platform/process"
	"github.com/NNull13/GoWorkerAI/v2/internal/tools"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

const (
	// maxSends is how many times a step may send with a tool.
	maxSends = 10
	// maxAnswer is how much of what the receiver answers goes back.
	maxAnswer = 2 << 10
	// minHidden is the length from which a part of the address may be its key.
	minHidden = 8
)

// Runner sends to webhooks. It lives as long as a step.
type Runner struct {
	Secrets process.Secrets

	mu   sync.Mutex
	sent map[string]int
}

// resolved is the address that a webhook had when it was read, or why it had none.
type resolved struct {
	target *url.URL
	err    error
}

// resolvedKey is the key of the resolved address in the context of one call.
type resolvedKey struct{}

// answer is what the agent reads. Without Sent it says what to correct.
type answer struct {
	Sent   bool   `json:"sent"`
	Status int    `json:"status,omitempty"`
	Answer string `json:"answer,omitempty"`
	Error  string `json:"error,omitempty"`
}

// Run sends one message.
func (r *Runner) Run(ctx context.Context, task string, def workflows.Tool, _ string, input json.RawMessage) ([]byte, bool, error) {
	var in struct {
		Body string `json:"body"`
	}
	if err := json.Unmarshal(input, &in); err != nil {
		return nil, false, err
	}
	key := task + "\x00" + def.Name
	r.mu.Lock()
	defer r.mu.Unlock()
	var result answer
	switch {
	case strings.TrimSpace(in.Body) == "":
		result.Error = "the body is empty"
	case r.sent[key] >= maxSends:
		result.Error = fmt.Sprintf("this step already sent %d times, which is the limit", maxSends)
	default:
		if r.sent == nil {
			r.sent = make(map[string]int)
		}
		// One that fails counts too: it may have arrived.
		r.sent[key]++
		var err error
		if result, err = r.send(ctx, def, in.Body); err != nil {
			return nil, false, err
		}
	}
	out, err := json.Marshal(result)
	return out, false, err
}

// Close implements tools.Runner.
func (*Runner) Close(string) {}

// Destination implements tools.Addresser with the host alone, because the rest of
// the address can be its key. The context keeps the address, because its secret
// can change before the message is sent.
func (r *Runner) Destination(ctx context.Context, def workflows.Tool, _ json.RawMessage) (context.Context, string) {
	target, err := r.target(ctx, def)
	ctx = context.WithValue(ctx, resolvedKey{}, resolved{target: target, err: err})
	if err != nil {
		return ctx, ""
	}
	return ctx, target.Host
}

// target returns the address that Destination left in ctx, or else resolves it.
func (r *Runner) target(ctx context.Context, def workflows.Tool) (*url.URL, error) {
	if known, ok := ctx.Value(resolvedKey{}).(resolved); ok {
		return known.target, known.err
	}
	address, err := process.ResolveRef(def.Credential, r.Secrets)
	if err != nil {
		return nil, err
	}
	target, err := url.Parse(address)
	if err != nil || target.Host == "" || (target.Scheme != "https" && target.Scheme != "http") {
		return nil, errors.New("the address of the webhook must start with https:// or http://")
	}
	return target, nil
}

// Check sends a message that says that it is a test.
func (r *Runner) Check(ctx context.Context, def workflows.Tool) error {
	result, err := r.send(ctx, def, "Test from GoWorkerAI: this webhook works.")
	if err == nil && !result.Sent {
		err = errors.New(result.Error)
	}
	return err
}

// send posts body once. Redirects are not followed, because they would take the
// message to an address that nobody chose.
func (r *Runner) send(ctx context.Context, def workflows.Tool, body string) (answer, error) {
	target, err := r.target(ctx, def)
	if err != nil {
		return answer{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target.String(), bytes.NewReader(payload(target.Hostname(), body)))
	if err != nil {
		return answer{}, errors.New("the address of the webhook is not valid")
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "GoWorkerAI")
	client := http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	res, reached, err := tools.Send(&client, req)
	if err != nil {
		// The error of the client has the whole address, which is a secret.
		if failure, ok := errors.AsType[*url.Error](err); ok {
			err = failure.Err
		}
		err = fmt.Errorf("send to %s: %w", target.Host, err)
		if reached {
			err = fmt.Errorf("%w: %w", tools.ErrUncertain, err)
		}
		return answer{}, err
	}
	defer func() { _ = res.Body.Close() }()
	data, err := tools.ReadReply(res)
	if err != nil {
		return answer{}, fmt.Errorf("%w: send to %s: %w", tools.ErrUncertain, target.Host, err)
	}
	result := answer{Sent: res.StatusCode >= 200 && res.StatusCode < 300, Status: res.StatusCode, Answer: shorten(hide(target, string(data)))}
	if !result.Sent {
		result.Error = target.Host + " answered " + res.Status
		if result.Answer != "" {
			result.Error += ": " + result.Answer
		}
	}
	return result, nil
}

// payload is what travels: a JSON object or list as it is, and any other text
// inside the field where chats look for it.
func payload(host, body string) []byte {
	trimmed := strings.TrimSpace(body)
	if (strings.HasPrefix(trimmed, "{") || strings.HasPrefix(trimmed, "[")) && json.Valid([]byte(trimmed)) {
		return []byte(trimmed)
	}
	field := "text"
	if host == "discord.com" || host == "discordapp.com" {
		field = "content"
	}
	data, _ := json.Marshal(map[string]string{field: body}) // A map of texts always encodes.
	return data
}

// hide takes the parts of the address that can be its key out of an answer,
// because some receivers repeat them when they refuse a request.
func hide(address *url.URL, text string) string {
	parts := strings.Split(address.Path, "/")
	for _, values := range address.Query() {
		parts = append(parts, values...)
	}
	for _, part := range parts {
		if len(part) >= minHidden {
			text = strings.ReplaceAll(text, part, "[hidden]")
		}
	}
	return text
}

func shorten(text string) string {
	text = strings.ToValidUTF8(strings.TrimSpace(text), "")
	if len(text) <= maxAnswer {
		return text
	}
	cut := maxAnswer
	for !utf8.RuneStart(text[cut]) {
		cut--
	}
	return text[:cut] + "…"
}
