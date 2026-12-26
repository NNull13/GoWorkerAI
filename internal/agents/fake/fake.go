//go:build unix

// Package fake is an agent adapter that starts no process. Its output derives
// only from the prompt unless configured, so tests and dry runs need no
// credentials.
package fake

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/agents"
	"github.com/NNull13/GoWorkerAI/v2/internal/platform/process"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

const defaultTimeout = 30 * time.Minute

// Config scripts the fake agent. The zero value emits a deterministic message
// and usage event derived from the prompt.
type Config struct {
	// Replies provides successive invocation results, then falls back to the default script.
	Replies []agents.Result
	// Capture observes each invocation and may be called concurrently.
	Capture   func(agents.Step)
	Events    []agents.Event     // emitted in order; nil means the default script
	Message   string             // final message; empty derives one from the prompt
	Usage     *agents.Usage      // reported in the Result; nil derives it from the prompt
	SessionID string             // reported in the Result
	ExitCode  int                // reported in the Result
	Failure   string             // reported in the Result
	Hang      bool               // block after the events until the context ends
	Quota     *agents.QuotaError // end the step with this usage-limit error after the events
	// QuotaByModel overrides the global quota script for the named models.
	QuotaByModel map[string]agents.QuotaError
}

// Agent is the fake adapter.
type Agent struct {
	cfg        Config
	mu         sync.Mutex
	invocation int
}

var _ agents.Agent = (*Agent)(nil)

// New returns a fake agent that follows cfg.
func New(cfg Config) *Agent {
	cfg.Events = slices.Clone(cfg.Events)
	cfg.Replies = slices.Clone(cfg.Replies)
	cfg.QuotaByModel = maps.Clone(cfg.QuotaByModel)
	if cfg.Usage != nil {
		u := *cfg.Usage
		cfg.Usage = &u
	}
	return &Agent{cfg: cfg}
}

// FullScript returns events that cover every agents.EventKind,
// with each tool_result paired to its tool_call and the session first.
func FullScript() []agents.Event {
	return []agents.Event{
		{Kind: agents.EventSession, SessionID: "fake-session"},
		{Kind: agents.EventMessage, Text: "working"},
		{Kind: agents.EventToolCall, Tool: "shell", CallID: "call-1", Text: "ls"},
		{Kind: agents.EventToolResult, Tool: "shell", CallID: "call-1", Text: "ok"},
		{Kind: agents.EventFileChange, Path: "main.go", Change: "modified"},
		{Kind: agents.EventError, Text: "recoverable problem"},
		{Kind: agents.EventUsage, Usage: agents.Usage{Known: true, TokensIn: 10, TokensOut: 5, Cached: 2}},
		{Kind: agents.EventMessage, Text: "done"},
	}
}

// Run emits the scripted events and returns the scripted result. It starts
// nothing, but honors cancellation, the step timeout, and the raw log.
func (a *Agent) Run(ctx context.Context, step agents.Step, sink func(agents.Event)) (res agents.Result, err error) {
	a.mu.Lock()
	index := a.invocation
	a.invocation++
	a.mu.Unlock()
	if a.cfg.Capture != nil {
		a.cfg.Capture(step)
	}
	res.ExitCode = -1
	if step.Timeout < 0 {
		return res, errors.New("fake: negative timeout")
	}
	ctx, cancel := process.WithTimeout(ctx, cmp.Or(step.Timeout, defaultTimeout))
	defer cancel()
	if ctx.Err() != nil {
		return res, fmt.Errorf("fake: not started: %w", context.Cause(ctx))
	}
	log, err := process.OpenLog(step.LogPath, 0)
	if err != nil {
		return res, err
	}
	if quota, ok := a.cfg.QuotaByModel[step.Model]; ok {
		log.Close("model usage limit")
		return res, &quota
	}
	if duration, ok := strings.CutPrefix(step.Model, "quota-"); ok {
		if delay, err := time.ParseDuration(duration); err == nil && delay > 0 {
			log.Close("model usage limit")
			return res, &agents.QuotaError{Scope: agents.QuotaModel, ResumeAt: time.Now().Add(delay)}
		}
	}
	sum := sha256.Sum256([]byte(step.Prompt))
	summary := fmt.Sprintf("fake: ok (prompt %d bytes, sha256 %x)", len(step.Prompt), sum[:6])
	message := cmp.Or(a.cfg.Message, summary)
	if a.cfg.Message == "" && index >= len(a.cfg.Replies) && step.Output != nil {
		data, _ := json.Marshal(sampleFields(step.Output.Fields))
		message += "\n```json\n" + string(data) + "\n```"
	}
	usage := agents.Usage{Known: true, TokensIn: int64(len(step.Prompt)), TokensOut: int64(len(message))}
	if a.cfg.Usage != nil {
		usage = *a.cfg.Usage
	}
	reply := agents.Result{
		Message: process.Clip(message, process.TailLimit), Output: process.Clip(message, process.OutputLimit),
		Usage: usage, SessionID: a.cfg.SessionID, ExitCode: a.cfg.ExitCode, Failure: a.cfg.Failure,
	}
	scripted := index < len(a.cfg.Replies)
	if scripted {
		reply = a.cfg.Replies[index]
		message, usage = reply.Message, reply.Usage
	}
	events := a.cfg.Events
	if events == nil {
		events = []agents.Event{
			{Kind: agents.EventMessage, Text: message},
			{Kind: agents.EventUsage, Usage: usage},
		}
		if scripted && reply.SessionID != "" {
			events = append([]agents.Event{{Kind: agents.EventSession, SessionID: reply.SessionID}}, events...)
		}
	}
	log.Write([]byte("adapter: fake\n---\n" + summary + "\n"))
	for _, ev := range events {
		if sink != nil {
			sink(ev)
		}
	}
	if a.cfg.Hang {
		<-ctx.Done()
		log.Close("stopped")
		return res, fmt.Errorf("fake: stopped: %w", context.Cause(ctx))
	}
	log.Close(fmt.Sprintf("exit status %d", reply.ExitCode))
	res = reply
	if a.cfg.Quota != nil {
		quota := *a.cfg.Quota
		return res, &quota
	}
	return res, nil
}

func sampleFields(schema []workflows.Input) map[string]any {
	fields := make(map[string]any, len(schema))
	for _, field := range schema {
		switch field.Type {
		case workflows.InputString:
			value := "fake"
			if len(field.Enum) > 0 {
				value = field.Enum[0]
			}
			fields[field.Name] = value
		case workflows.InputInteger, workflows.InputDecimal:
			fields[field.Name] = 0
		case workflows.InputList:
			fields[field.Name] = []map[string]any{sampleFields(field.Fields)}
		case workflows.InputBoolean:
			fields[field.Name] = false
		}
	}
	return fields
}
