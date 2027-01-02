// Package output keeps what an agent says while it works: its events, its usage and
// the session it can go on with.
package output

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"sync"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/agents"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/statedir"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

// Recorder stores what the steps of an attempt report.
type Recorder struct {
	Store storage.Store
}

// CheckTiming is how long a check took: the check command plus check.lint, and
// the wait for a check slot when there was one.
type CheckTiming struct {
	DurationMS int64 `json:"duration_ms"`
	QueuedMS   int64 `json:"queued_ms,omitempty"`
}

// RecordStep stores an event of a step of a running attempt.
func (h *Recorder) RecordStep(ctx context.Context, task tasks.Task, kind tasks.EventKind, index int, data any) error {
	payload, err := json.Marshal(data)
	if err != nil {
		return err
	}
	return h.Store.RecordAgentEvents(ctx, task.ID, task.AttemptID, []tasks.Event{{Kind: kind, Step: index, Data: payload}})
}

const (
	// DefaultMaxOutputBytes bounds captured event stream bytes per step when no
	// profile override is set (4 MiB).
	DefaultMaxOutputBytes = 4 << 20

	agentEventLimit     = 500
	agentToolLimit      = 100
	agentSampleLimit    = 50
	agentSampleInterval = 20
	agentFlushInterval  = 200 * time.Millisecond
)

type outputLimitError struct{ limit int }

func (e outputLimitError) Error() string {
	return fmt.Sprintf("output limit reached (%d bytes)", e.limit)
}

// Attempt carries the budget across steps. Usage has its own slot and
// is appended before the attempt closes so a delivered cursor stays immutable.
type Attempt struct {
	Ledger
	Recorder     *Recorder
	Task         tasks.Task
	Usage        *UsageObservation
	regular      int
	extraTools   int
	extraSampled int
	overflow     int
	lost         loss
	overLimit    loss // reported once, when the attempt ends
}

// loss counts observations omitted from the log, with the step of the latest omissions.
type loss struct {
	events int
	stepID string
	step   int
}

// UsageObservation is the last usage that an agent reported, and for which call.
type UsageObservation struct {
	StepID                                string
	Step                                  int
	Usage                                 agents.Usage
	PromptBytes, FixAttempt, Continuation int
}

func (a *Attempt) admit(kind tasks.EventKind) bool {
	if a.regular < agentEventLimit {
		a.regular++
		return true
	}
	if kind == tasks.AgentToolCall && a.extraTools < agentToolLimit {
		a.extraTools++
		return true
	}
	if a.extraSampled == agentSampleLimit {
		return false
	}
	a.overflow++
	if a.overflow%agentSampleInterval != 0 {
		return false
	}
	a.extraSampled++
	return true
}

// FlushUsage stores the last usage of the step that ran.
func (a *Attempt) FlushUsage(ctx context.Context) {
	last := a.Usage
	if last == nil {
		return
	}
	u := last.Usage
	payload := Payload{
		AttemptID: a.Task.AttemptID, StepID: last.StepID,
		Usage: map[string]any{
			"known": u.Known, "tokens_in": u.TokensIn, "tokens_out": u.TokensOut,
			"tokens_cached": u.Cached, "tokens_reasoning": u.Reasoning,
			"cost": map[string]any{"known": u.Cost.Known, "micro_usd": u.Cost.MicroUSD},
		},
	}
	if u.Known && !u.CacheUnknown && u.Cached >= 0 && u.Cached <= u.TokensIn {
		payload.Usage["tokens_fresh"] = u.TokensIn - u.Cached
	}
	payload.PromptBytes, payload.FixAttempt, payload.Continuation = &last.PromptBytes, &last.FixAttempt, &last.Continuation
	a.persist(ctx, last.StepID, []tasks.Event{payload.event(tasks.AgentUsage, last.Step)})
	a.Usage = nil
}

// persist stores events with a notice of any unreported losses.
func (a *Attempt) persist(ctx context.Context, stepID string, events []tasks.Event) {
	batch := events
	if a.lost.events > 0 {
		batch = append([]tasks.Event{a.lossNotice()}, events...)
	}
	// Cancellation stops the agent but its last observations still belong to
	// the attempt until the executor commits the terminal transition. There is
	// no deadline either: all agents share one write connection, and a wait for
	// it is no reason to lose events. The agent goes on meanwhile, and what it
	// reports waits in Step.pending, which admit and OutputLimit bound.
	if err := a.Recorder.Store.RecordAgentEvents(context.WithoutCancel(ctx), a.Task.ID, a.Task.AttemptID, batch); err != nil {
		log.Printf("record agent events for task %s: %d lost: %v", a.Task.ID, len(events), err)
		a.addLoss(len(events), stepID, events[0].Step)
		return
	}
	a.lost = loss{}
}

func (a *Attempt) addLoss(count int, stepID string, step int) {
	a.lost = loss{events: a.lost.events + count, stepID: stepID, step: step}
}

func (a *Attempt) lossNotice() tasks.Event {
	payload := Payload{
		AttemptID: a.Task.AttemptID, StepID: a.lost.stepID, Reason: ReasonEventsLost,
		Text: fmt.Sprintf("observations omitted from this task log: %d", a.lost.events), LostEvents: a.lost.events,
	}
	return payload.event(tasks.AgentError, a.lost.step)
}

// ReportLoss stores any remaining loss notice after the attempt ends, retrying
// while the daemon runs. Cancelling the task does not cancel its audit write.
func (a *Attempt) ReportLoss(stopping context.Context, retryEvery time.Duration) {
	if over := a.overLimit; over.events > 0 {
		a.addLoss(over.events, over.stepID, over.step)
		a.overLimit = loss{}
	}
	if a.lost.events == 0 {
		return
	}
	notice := a.lossNotice()
	for retried := false; ; retried = true {
		err := a.Recorder.Store.RecordTaskEvent(context.WithoutCancel(stopping), a.Task.ID, notice)
		if err == nil {
			a.lost = loss{}
			return
		}
		if !retried {
			log.Printf("record the %d lost events of task %s: %v", a.lost.events, a.Task.ID, err)
		}
		if errors.Is(err, storage.ErrNotFound) {
			return
		}
		select {
		case <-stopping.Done():
			return
		case <-time.After(retryEvery):
		}
	}
}

// Step takes what the agent of one step reports.
type Step struct {
	Attempt        *Attempt
	ID             string
	Index          int
	Member         string // team member name for role steps, else the profile ID
	MaxOutputBytes int
	Choice         workflows.Choice // what runs the step, when its profile has several choices
	ModelFallback  bool
	Cut            string // what to tell the agent about a previous run of the step that did not finish
	BindProfile    func(context.Context) func()
	ResumeRevision string
	ReviseSession  string
	// Check is the timing of the check run this output belongs to.
	Check CheckTiming

	mu            sync.Mutex
	pending       []agentObservation
	discarded     int
	lastMessage   bool
	capturedBytes int
	capExceeded   bool
	cancel        context.CancelCauseFunc
}

// Seat names who holds the conversation of the step: the member, and the adapter
// when its profile can run on several. A session of one adapter means nothing to
// another.
func (s *Step) Seat() string {
	if s.Choice.Adapter == "" {
		return s.Member
	}
	return s.Member + "@" + s.Choice.Adapter
}

// OutputLimit returns how many bytes the agent may print.
func (s *Step) OutputLimit() int {
	if s.MaxOutputBytes <= 0 {
		return DefaultMaxOutputBytes
	}
	return s.MaxOutputBytes
}

// Run runs the agent and stores its events while it works.
func (s *Step) Run(ctx context.Context, agent agents.Agent, step agents.Step) (agents.Result, error) {
	runCtx, cancel := context.WithCancelCause(ctx)
	s.mu.Lock()
	s.cancel = cancel
	s.capturedBytes = 0
	s.capExceeded = false
	s.mu.Unlock()
	defer func() {
		cancel(nil)
		s.mu.Lock()
		s.cancel = nil
		s.mu.Unlock()
	}()

	stop, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		tick := time.NewTicker(agentFlushInterval)
		defer tick.Stop()
		for {
			select {
			case <-tick.C:
				s.flush(ctx)
			case <-stop:
				s.flush(ctx)
				return
			}
		}
	}()
	revoke := func() {}
	if s.BindProfile != nil {
		revoke = s.BindProfile(runCtx)
	}
	result, err := agent.Run(runCtx, step, s.observe)
	revoke()
	close(stop)
	<-done
	s.mu.Lock()
	exceeded := s.capExceeded
	limit := s.OutputLimit()
	s.mu.Unlock()
	if exceeded {
		limitErr := outputLimitError{limit: limit}
		statedir.AppendNote(step.LogPath, fmt.Sprintf("\n[%s: stream stopped]\n", limitErr.Error()))
		if errors.Is(err, agents.ErrUncertain) {
			return result, fmt.Errorf("%w: %w", err, limitErr)
		}
		return result, limitErr
	}
	return result, err
}

func (s *Step) observe(event agents.Event) {
	kind := agentEventKind(event.Kind)
	if kind == "" {
		return
	}
	s.mu.Lock()
	if kind == tasks.AgentUsage {
		s.Attempt.observe(event)
		s.Attempt.Usage = &UsageObservation{StepID: s.ID, Step: s.Index, Usage: event.Usage}
		s.mu.Unlock()
		return
	}
	if s.capExceeded {
		s.mu.Unlock()
		return
	}
	n := eventBytes(event)
	limit := s.OutputLimit()
	if limit > 0 && s.capturedBytes+n > limit {
		s.capExceeded = true
		cancel := s.cancel
		s.mu.Unlock()
		if cancel != nil {
			cancel(outputLimitError{limit: limit})
		}
		return
	}
	s.capturedBytes += n
	s.Attempt.observe(event)
	payload := Payload{
		AttemptID: s.Attempt.Task.AttemptID, StepID: s.ID,
		Text: event.Text, Tool: event.Tool, CallID: event.CallID,
		Path: event.Path, Change: event.Change, SessionID: event.SessionID,
	}
	defer s.mu.Unlock()
	consecutive := s.lastMessage
	s.lastMessage = false
	if kind == tasks.AgentMessage && consecutive && len(s.pending) > 0 {
		last := &s.pending[len(s.pending)-1].payload
		if len(last.Text) < storage.MaxAgentEventBytes && !last.Truncated {
			// Adapters send whole messages or lines, never pieces of one.
			payload.Text = "\n" + payload.Text
			last.Text += payload.clipText(storage.MaxAgentEventBytes - len(last.Text))
			last.Truncated = payload.Truncated
			s.lastMessage = true
			return
		}
	}
	if !s.Attempt.admit(kind) {
		s.discarded++
		return
	}
	payload.clip(storage.MaxAgentEventBytes)
	s.pending = append(s.pending, agentObservation{kind, payload})
	s.lastMessage = kind == tasks.AgentMessage
}

func (s *Step) flush(ctx context.Context) {
	s.mu.Lock()
	pending := s.pending
	discarded := s.discarded
	s.pending = nil
	s.discarded = 0
	s.mu.Unlock()
	if discarded > 0 {
		s.Attempt.overLimit = loss{events: s.Attempt.overLimit.events + discarded, stepID: s.ID, step: s.Index}
	}
	if len(pending) == 0 {
		return
	}
	events := make([]tasks.Event, 0, len(pending))
	for _, observation := range pending {
		events = append(events, observation.payload.event(observation.kind, s.Index))
	}
	s.Attempt.persist(ctx, s.ID, events)
}

// Stable reason codes for an agent step that must not reach approval.
const (
	ReasonNoChanges       = "no_changes"
	ReasonIncomplete      = "incomplete"
	ReasonReadOnlyChanged = "read_only_changed"
)

// ReasonEventsLost marks the notice that events are missing from the log of a task.
const ReasonEventsLost = "events_lost"

// RecordReason adds a feed observation that names why a step failed.
func (a *Attempt) RecordReason(ctx context.Context, stepID string, index int, reason string) {
	payload := Payload{AttemptID: a.Task.AttemptID, StepID: stepID, Reason: reason}
	switch reason {
	case ReasonReadOnlyChanged:
		payload.Text = "the read-only agent changed files"
	case ReasonNoChanges:
		payload.Text = "the agent made no changes"
	default:
		payload.Text = "the agent reported unfinished work"
	}
	a.persist(ctx, stepID, []tasks.Event{payload.event(tasks.AgentError, index)})
}
