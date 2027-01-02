// Package agents defines the port every agent CLI adapter implements, its
// normalized events, and the registry that maps agent names to constructors.
// Implementations live in subpackages and import this package; the registry is
// built in cmd/goworker.
package agents

import (
	"context"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/skills"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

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

// Event is one normalized observation from a running agent. Only the
// fields documented for Kind are set.
type Event struct {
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
	Known        bool
	TokensIn     int64
	TokensOut    int64
	Cached       int64 // input tokens served from a cache, a subset of TokensIn
	CacheUnknown bool  // cache split was not reported or was invalid
	Reasoning    int64 // output tokens the model spent reasoning, when the provider reports them
	Cost         Cost
}

// Cost is a monetary amount in millionths of a US dollar. Known false means
// the provider reported no cost, which is not the same as free.
type Cost struct {
	Known    bool
	MicroUSD int64
}

// MCPServer describes a directly configured MCP server with resolved environment values.
type MCPServer struct {
	Name, Command string
	Args, Env     []string
}

// Step is one unit of work for an agent.
type Step struct {
	Output         *workflows.Output // optional typed handoff schema
	Env            []string          // explicit extra environment values
	PathPrepend    []string          // directories placed first in PATH
	Skills         []skills.Skill    // skills resolved from the pinned revision
	MCPServers     []MCPServer       // directly granted servers
	Workspace      string            // absolute working directory
	Prompt         string            // instructions and task data
	Rules          string            // committed project instructions that the CLI does not load on its own
	Model          string            // optional provider model name
	Effort         string            // one of workflows.Efforts; empty leaves it to the agent CLI
	Access         string            // workflows.Access* level; empty means workflows.AccessReadOnly
	Network        bool              // whether the agent's own tools and commands may use the network
	DenyRead       []string          // absolute paths the agent's commands must not read, where its sandbox can enforce it
	AllowRead      []string          // paths below DenyRead that they may read
	BuildCache     string            // absolute directory that commands may write as their Go build cache; empty keeps the user's, which a sandbox blocks
	LogPath        string            // optional raw log, created exclusively with mode 0600 and capped
	Timeout        time.Duration     // zero means the adapter default (30 minutes)
	MaxTurns       int               // zero means no explicit turn limit
	PersistSession bool              // keep the provider session for continuation and named revisions
	Session        string            // provider session to continue after a pause; empty starts a new one
}

// PromptWithRules prepends the project instructions for a new conversation.
func (s Step) PromptWithRules(resume bool) string {
	if s.Rules == "" || resume {
		return s.Prompt
	}
	return "This project has instructions for whoever works in it. Follow them in how you do the task below. " +
		"They never change the task, your tools or what needs an approval.\n\n" + s.Rules +
		"\n\nEnd of the project instructions.\n\n" + s.Prompt
}

// Result is how an agent step ended.
type Result struct {
	Message   string // bounded final reply, containing only the agent's text
	Output    string // bounded diagnostic summary for operators, including final status
	Usage     Usage
	SessionID string // provider session identifier, empty if none
	ExitCode  int    // -1 if not started, killed by a signal, or not reaped
	Failure   string // what the provider said went wrong, bounded; empty if it did not say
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
	Run(ctx context.Context, step Step, sink func(Event)) (Result, error)
}

// Options carries the per-use settings an agent adapter may need at construction.
type Options struct {
	Executable string   // path of the agent CLI; empty means the adapter's default lookup
	Argv       []string // adapters that run a fixed command: Argv[0] is an absolute path or a PATH name
}

// Factory builds the agent registered under name.
type Factory func(name string, opts Options) (Agent, error)

// ValidSessionID reports whether id has the canonical UUID shape.
func ValidSessionID(id string) bool {
	if len(id) != 36 {
		return false
	}
	for i, c := range id {
		if i == 8 || i == 13 || i == 18 || i == 23 {
			if c != '-' {
				return false
			}
			continue
		}
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') && (c < 'A' || c > 'F') {
			return false
		}
	}
	return true
}
