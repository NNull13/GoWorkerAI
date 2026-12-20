package runtime

import (
	"context"
	"errors"
	"time"
)

// ErrUncertain means termination of an agent process group could not be verified.
var ErrUncertain = errors.New("termination could not be verified")

// EventKind names a normalized agent event.
type EventKind string

// The normalized event kinds every agent adapter speaks.
const (
	EventMessage    EventKind = "message"     // agent text; adapters report unrecognized output as message text
	EventToolCall   EventKind = "tool_call"   // the agent invoked a tool
	EventToolResult EventKind = "tool_result" // a tool call finished
	EventFileChange EventKind = "file_change" // the agent created, edited, or deleted a file
	EventUsage      EventKind = "usage"       // cumulative usage so far
	EventError      EventKind = "error"       // the agent or its CLI reported a failure
	EventSession    EventKind = "session"     // the provider session or thread identifier
)

// AgentEventKinds returns every defined event kind.
func AgentEventKinds() []EventKind {
	return []EventKind{
		EventMessage, EventToolCall, EventToolResult, EventFileChange,
		EventUsage, EventError, EventSession,
	}
}

// AgentEvent is one normalized observation from a running agent. Only the
// fields documented for Kind are set.
type AgentEvent struct {
	Kind      EventKind
	Text      string // message, error: the text; tool_result: the output summary
	Tool      string // tool_call, tool_result: tool name
	CallID    string // tool_call, tool_result: pairs a result with its call
	Path      string // file_change: path relative to the workspace
	Change    string // file_change: "created", "modified", or "deleted"
	Usage     Usage  // usage: cumulative totals so far
	SessionID string // session: provider session or thread identifier
}

// Usage reports what a step consumed. Known false means the adapter could not
// tell; it is distinct from a known zero and all other fields are then zero.
type Usage struct {
	Known     bool
	TokensIn  int64
	TokensOut int64
	Cached    int64 // input tokens served from a cache, a subset of TokensIn
	Cost      Cost
}

// Cost is a monetary amount in millionths of a US dollar. Known false means
// the provider reported no cost, which is not the same as free.
type Cost struct {
	Known    bool
	MicroUSD int64
}

// AgentStep is one unit of work for an agent.
type AgentStep struct {
	Workspace string        // absolute working directory
	Prompt    string        // instructions and task data
	Model     string        // optional provider model name
	Sandbox   string        // provider sandbox mode, such as "read-only" or "workspace-write"
	LogPath   string        // optional raw log, created exclusively with mode 0600 and capped
	Timeout   time.Duration // zero means the adapter default (30 minutes)
}

// Result is how an agent step ended.
type Result struct {
	Message   string // the agent's final message, bounded
	Output    string // bounded summary: useful output and final status
	Usage     Usage
	SessionID string // provider session identifier, empty if none
	ExitCode  int    // -1 if not started, killed by a signal, or not reaped
}

// Agent runs one step with a local agent CLI.
//
// Run reports progress through sink, which may be nil. Run calls sink from one
// goroutine at a time, in order, and never after Run returns, so a sink needs
// no locking of its own. Run may call sink while holding internal locks: a
// sink must return quickly and must not call back into the agent.
//
// A non-zero exit is reported through Result.ExitCode, not the error. The
// error reports invalid steps, start failures, cancellation or timeout
// (wrapping the context cause), ErrUncertain, and an agent that ended
// without completing its turn. The Result is still filled in as far as it is
// known.
type Agent interface {
	Run(ctx context.Context, step AgentStep, sink func(AgentEvent)) (Result, error)
}

// AgentOptions carries the per-use settings an agent adapter may need at construction.
type AgentOptions struct {
	Executable string   // path of the agent CLI; empty means the adapter's default lookup
	Argv       []string // adapters that run a fixed command: Argv[0] is an absolute path or a PATH name
}

// AgentFactory builds the agent registered under name.
type AgentFactory func(name string, opts AgentOptions) (Agent, error)
