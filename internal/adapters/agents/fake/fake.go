//go:build unix

// Package fake is an agent adapter that starts no process. Its output derives
// only from the prompt unless configured, so tests and dry runs need no
// credentials.
package fake

import (
	"cmp"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"time"

	"github.com/NNull13/GoWorkerAI/internal/platform/process"
	"github.com/NNull13/GoWorkerAI/internal/runtime"
)

const defaultTimeout = 30 * time.Minute

// Config scripts the fake agent. The zero value emits a deterministic message
// and usage event derived from the prompt.
type Config struct {
	Events    []runtime.AgentEvent // emitted in order; nil means the default script
	Message   string               // final message; empty derives one from the prompt
	Usage     *runtime.Usage       // reported in the Result; nil derives it from the prompt
	SessionID string               // reported in the Result
	ExitCode  int                  // reported in the Result
	Hang      bool                 // block after the events until the context ends
}

// Agent is the fake adapter.
type Agent struct{ cfg Config }

var _ runtime.Agent = (*Agent)(nil)

// New returns a fake agent that follows cfg.
func New(cfg Config) *Agent { return &Agent{cfg: cfg} }

// FullScript returns events that cover every kind in runtime.AgentEventKinds,
// with each tool_result paired to its tool_call and the session first.
func FullScript() []runtime.AgentEvent {
	return []runtime.AgentEvent{
		{Kind: runtime.EventSession, SessionID: "fake-session"},
		{Kind: runtime.EventMessage, Text: "working"},
		{Kind: runtime.EventToolCall, Tool: "shell", CallID: "call-1", Text: "ls"},
		{Kind: runtime.EventToolResult, Tool: "shell", CallID: "call-1", Text: "ok"},
		{Kind: runtime.EventFileChange, Path: "main.go", Change: "modified"},
		{Kind: runtime.EventError, Text: "recoverable problem"},
		{Kind: runtime.EventUsage, Usage: runtime.Usage{Known: true, TokensIn: 10, TokensOut: 5, Cached: 2}},
		{Kind: runtime.EventMessage, Text: "done"},
	}
}

// Run emits the scripted events and returns the scripted result. It starts
// nothing, but honors cancellation, the step timeout, and the raw log.
func (a *Agent) Run(ctx context.Context, step runtime.AgentStep, sink func(runtime.AgentEvent)) (res runtime.Result, err error) {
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
	sum := sha256.Sum256([]byte(step.Prompt))
	summary := fmt.Sprintf("fake: ok (prompt %d bytes, sha256 %x)", len(step.Prompt), sum[:6])
	message := cmp.Or(a.cfg.Message, summary)
	usage := runtime.Usage{Known: true, TokensIn: int64(len(step.Prompt)), TokensOut: int64(len(message))}
	if a.cfg.Usage != nil {
		usage = *a.cfg.Usage
	}
	events := a.cfg.Events
	if events == nil {
		events = []runtime.AgentEvent{
			{Kind: runtime.EventMessage, Text: message},
			{Kind: runtime.EventUsage, Usage: usage},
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
	log.Close(fmt.Sprintf("exit status %d", a.cfg.ExitCode))
	return runtime.Result{
		Message: process.Clip(message, process.TailLimit), Output: process.Clip(message, process.OutputLimit),
		Usage: usage, SessionID: a.cfg.SessionID, ExitCode: a.cfg.ExitCode,
	}, nil
}
