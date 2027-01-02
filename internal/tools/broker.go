// Package tools enforces catalog grants and records tool calls.
package tools

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

// Why a call to a tool did not run, or did not end well.
var (
	ErrNotGranted    = errors.New("tool not granted")
	ErrNeedsApproval = errors.New("tool needs approval")
	ErrInvalidInput  = errors.New("invalid tool input")
	ErrTimeout       = errors.New("tool timeout")
	ErrUnknownTool   = errors.New("unknown tool")
	// ErrUncertain reports a failure after the tool began to act, such as a
	// connection that broke before the answer.
	ErrUncertain = errors.New("the tool may have acted already")
)

// MaxOutput is the most bytes of a tool result that an agent receives.
const MaxOutput = 64 * 1024

// Request identifies a call and the caller's profile grants.
type Request struct {
	TaskID, Member string
	Grants         []string
	Tool           string
	Input          json.RawMessage
}

// Result contains bounded tool output and execution metadata.
type Result struct {
	Output    []byte
	Truncated bool
	Duration  time.Duration
}

// Call contains only non-sensitive audit metadata.
type Call struct {
	Member      string `json:"member"`
	Tool        string `json:"tool"`
	InputSHA256 string `json:"input_sha256"`
	Result      string `json:"result"`
	DurationMS  int64  `json:"duration_ms"`
	Truncated   bool   `json:"truncated"`
	// Acts says that the tool can send, publish, pay or delete something, and
	// that it ran.
	Acts bool `json:"acts,omitempty"`
}

// Auditor persists one call record.
type Auditor interface {
	Record(context.Context, string, Call) error
}

// Runner executes a tool definition.
type Runner interface {
	Run(context.Context, string, workflows.Tool, string, json.RawMessage) ([]byte, bool, error)
	Close(string)
}

// Info is what a tool says of itself.
type Info struct {
	Name, Description string
	InputSchema       map[string]any
	// ReadOnly is a hint of the tool: it says that it changes nothing.
	ReadOnly bool
}

// Describer is a Runner whose tools describe themselves.
type Describer interface {
	Describe(context.Context, string, workflows.Tool) ([]Info, error)
}

// Addresser is a Runner that knows where a tool sends an input. The text is shown
// to people, so it never holds a credential. Run with the returned context sends
// there, even if the configuration changes in between.
type Addresser interface {
	Destination(context.Context, workflows.Tool, json.RawMessage) (context.Context, string)
}

// Broker enforces policy before invoking registered runners.
type Broker struct {
	catalog []workflows.Tool
	runners map[string]Runner
	audit   Auditor
}

// New constructs a broker from a catalog and runners keyed by tool kind.
func New(catalog workflows.Catalog, runners map[string]Runner, audit Auditor) *Broker {
	return &Broker{catalog: slices.Clone(catalog.Tools), runners: runners, audit: audit}
}

// Call checks authority, validates input, executes, and audits one request.
func (b *Broker) Call(ctx context.Context, req Request) (result Result, err error) {
	start := time.Now()
	status := "error"
	acts := false
	defer func() {
		result.Duration = time.Since(start)
		if b.audit != nil {
			sum := sha256.Sum256(req.Input)
			aerr := b.audit.Record(context.WithoutCancel(ctx), req.TaskID, Call{Member: req.Member, Tool: req.Tool, InputSHA256: hex.EncodeToString(sum[:]), Result: status, DurationMS: result.Duration.Milliseconds(), Truncated: result.Truncated, Acts: acts})
			if aerr != nil {
				err = errors.Join(err, errors.New("tool audit failed"))
			}
		}
	}()
	var def workflows.Tool
	found := false
	suffix := ""
	for _, t := range b.catalog {
		if req.Tool == t.Name || t.Kind == "mcp" && strings.HasPrefix(req.Tool, t.Name+".") && slices.Contains(t.Expose, strings.TrimPrefix(req.Tool, t.Name+".")) {
			if !found || len(t.Name) > len(def.Name) {
				def = t
				found = true
				suffix = strings.TrimPrefix(req.Tool, t.Name+".")
			}
		}
	}
	granted := slices.Contains(req.Grants, req.Tool)
	if found && def.Kind == "mcp" {
		granted = granted || slices.Contains(req.Grants, def.Name) || slices.Contains(req.Grants, def.Name+".*")
	}
	if !granted {
		status = "denied"
		return result, ErrNotGranted
	}
	if !found {
		return result, ErrUnknownTool
	}
	if def.Effect {
		status = "denied"
		return result, ErrNeedsApproval
	}
	if err = Validate(def.InputSchema, req.Input); err != nil {
		status = "invalid"
		return result, fmt.Errorf("%w: %w", ErrInvalidInput, err)
	}
	runner := b.runners[def.Kind]
	if runner == nil {
		return result, errors.New("tool runner unavailable")
	}
	if def.Kind == "mcp" && def.Mode == "direct" {
		return result, errors.New("direct tool is handled by the agent CLI")
	}
	callctx := ctx
	cancel := func() {}
	if def.Timeout > 0 {
		callctx, cancel = context.WithTimeout(ctx, def.Timeout)
	}
	defer cancel()
	acts = def.Acts()
	result.Output, result.Truncated, err = runner.Run(callctx, req.TaskID, def, suffix, req.Input)
	if len(result.Output) > MaxOutput {
		result.Output = result.Output[:MaxOutput]
		result.Truncated = true
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(callctx.Err(), context.DeadlineExceeded) {
		status = "timeout"
		return result, ErrTimeout
	}
	if err != nil {
		if ctx.Err() != nil {
			return result, ctx.Err()
		}
		// The errors of the daemon, of a mail, of a webhook and of the code of a person name no
		// secrets, and tell the agent what to correct.
		clean := def.Kind == "hub" || def.Kind == "code" || def.Kind == "mail" || def.Kind == "webhook"
		switch uncertain := errors.Is(err, ErrUncertain); {
		case clean && uncertain:
			return result, err
		case uncertain:
			return result, ErrUncertain
		case clean:
			return result, fmt.Errorf("tool execution failed: %w", err)
		}
		return result, errors.New("tool execution failed")
	}
	status = "ok"
	return result, nil
}

// Describe returns what a server says of its tools, or nothing for a definition
// that has its description in the catalog.
func (b *Broker) Describe(ctx context.Context, taskID string, def workflows.Tool) ([]Info, error) {
	describer, ok := b.runners[def.Kind].(Describer)
	if !ok || def.Mode == "direct" {
		return nil, nil
	}
	return describer.Describe(ctx, taskID, def)
}

// Destination says where the tool would send input, or nothing when its runner
// does not know. Call with the returned context sends there.
func (b *Broker) Destination(ctx context.Context, tool string, input json.RawMessage) (context.Context, string) {
	for _, def := range b.catalog {
		if def.Name != tool {
			continue
		}
		if addresser, ok := b.runners[def.Kind].(Addresser); ok {
			return addresser.Destination(ctx, def, input)
		}
	}
	return ctx, ""
}

// Close releases resources for an ended task.
func (b *Broker) Close(taskID string) {
	for _, r := range b.runners {
		r.Close(taskID)
	}
}
