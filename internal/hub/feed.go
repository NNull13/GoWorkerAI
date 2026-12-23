package hub

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/NNull13/GoWorkerAI/v2/internal/agents"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
)

// Feed broadcasts committed writes to all readers waiting for the next audit event.
// Its zero value is ready to use.
type Feed struct {
	mu      sync.Mutex
	changed chan struct{}
	tasks   map[string]chan struct{}
}

func (f *Feed) watch(taskID string) <-chan struct{} {
	f.mu.Lock()
	defer f.mu.Unlock()
	if taskID != "" {
		if f.tasks == nil {
			f.tasks = make(map[string]chan struct{})
		}
		if f.tasks[taskID] == nil {
			f.tasks[taskID] = make(chan struct{})
		}
		return f.tasks[taskID]
	}
	if f.changed == nil {
		f.changed = make(chan struct{})
	}
	return f.changed
}

func (f *Feed) signalTasks(ids []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.changed != nil {
		close(f.changed)
		f.changed = nil
	}
	for _, id := range ids {
		if id == "" {
			for task, ch := range f.tasks {
				close(ch)
				delete(f.tasks, task)
			}
			continue
		}
		if f.tasks[id] != nil {
			close(f.tasks[id])
			delete(f.tasks, id)
		}
	}
}

func (f *Feed) signal() {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.changed != nil {
		close(f.changed)
		f.changed = nil
	}
	for id, ch := range f.tasks {
		close(ch)
		delete(f.tasks, id)
	}
}

// Events returns the next page of the audit feed, waiting for matching events if
// requested. A hub that stops ends the wait, so readers do not hold up the daemon.
func (h *Hub) Events(ctx context.Context, after int64, limit int, wait time.Duration, taskID string) ([]storage.FeedEvent, error) {
	if taskID != "" {
		if _, err := h.db.Get(ctx, taskID); err != nil {
			return nil, err
		}
	}
	if wait <= 0 {
		return h.db.EventsAfter(ctx, after, limit, taskID)
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()
	for {
		// Subscribe before querying so a commit between the query and select
		// cannot leave this request waiting on the next generation.
		changed := h.feed.watch(taskID)
		events, err := h.db.EventsAfter(ctx, after, limit, taskID)
		if err != nil || len(events) != 0 {
			return events, err
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-timer.C:
			return events, nil
		case <-h.stopping.Done():
			return events, nil
		case <-changed:
		}
	}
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

// attemptOutput carries the budget across steps. Usage has its own slot and
// is appended before the attempt closes so a delivered cursor stays immutable.
type attemptOutput struct {
	attemptLedger
	hub          *Hub
	task         tasks.Task
	usage        *usageObservation
	regular      int
	extraTools   int
	extraSampled int
	overflow     int
}

type usageObservation struct {
	stepID                                string
	step                                  int
	usage                                 agents.Usage
	promptBytes, fixAttempt, continuation int
}

func (a *attemptOutput) admit(kind tasks.EventKind) bool {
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

func (a *attemptOutput) flushUsage(ctx context.Context) {
	last := a.usage
	if last == nil {
		return
	}
	u := last.usage
	payload := agentPayload{
		AttemptID: a.task.AttemptID, StepID: last.stepID,
		Usage: map[string]any{
			"known": u.Known, "tokens_in": u.TokensIn, "tokens_out": u.TokensOut,
			"tokens_cached": u.Cached, "tokens_reasoning": u.Reasoning,
			"cost": map[string]any{"known": u.Cost.Known, "micro_usd": u.Cost.MicroUSD},
		},
	}
	if u.Known && !u.CacheUnknown && u.Cached >= 0 && u.Cached <= u.TokensIn {
		payload.Usage["tokens_fresh"] = u.TokensIn - u.Cached
	}
	payload.PromptBytes, payload.FixAttempt, payload.Continuation = &last.promptBytes, &last.fixAttempt, &last.continuation
	a.persist(ctx, []tasks.Event{payload.event(tasks.AgentUsage, last.step)})
	a.usage = nil
}

func (a *attemptOutput) persist(ctx context.Context, events []tasks.Event) {
	// Cancellation stops the agent but its last observations still belong to
	// the attempt until the executor commits the terminal transition.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if err := a.hub.db.RecordAgentEvents(ctx, a.task.ID, a.task.AttemptID, events); err != nil {
		log.Printf("record agent events for task %s: %v", a.task.ID, err)
	}
}

type stepOutput struct {
	attempt        *attemptOutput
	id             string
	index          int
	member         string // team member name for role steps, else the profile ID
	maxOutputBytes int
	model          string
	modelFallback  bool
	cut            bool // the daemon stopped during the previous run of the step
	bindProfile    func(context.Context) func()
	resumeRevision string
	reviseSession  string
	// digest is the coordinator wake digest appended to the prompt, if any.
	digest string
	// check is the timing of the check run this output belongs to.
	check checkTiming

	mu            sync.Mutex
	pending       []agentObservation
	lastMessage   bool
	capturedBytes int
	capExceeded   bool
	cancel        context.CancelCauseFunc
}

func (s *stepOutput) outputLimit() int {
	if s.maxOutputBytes <= 0 {
		return DefaultMaxOutputBytes
	}
	return s.maxOutputBytes
}

type agentObservation struct {
	kind    tasks.EventKind
	payload agentPayload
}

type agentPayload struct {
	AttemptID    string         `json:"attempt_id"`
	StepID       string         `json:"step_id"`
	Text         string         `json:"text,omitempty"`
	Tool         string         `json:"tool,omitempty"`
	CallID       string         `json:"call_id,omitempty"`
	Path         string         `json:"path,omitempty"`
	Change       string         `json:"change,omitempty"`
	SessionID    string         `json:"session_id,omitempty"`
	Usage        map[string]any `json:"usage,omitempty"`
	Truncated    bool           `json:"truncated,omitempty"`
	Reason       string         `json:"reason,omitempty"`
	PromptBytes  *int           `json:"prompt_bytes,omitempty"`
	FixAttempt   *int           `json:"fix_attempt,omitempty"`
	Continuation *int           `json:"continuation,omitempty"`
}

func (s *stepOutput) run(ctx context.Context, agent agents.Agent, step agents.Step) (agents.Result, error) {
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
	if s.bindProfile != nil {
		revoke = s.bindProfile(runCtx)
	}
	result, err := agent.Run(runCtx, step, s.observe)
	revoke()
	close(stop)
	<-done
	s.mu.Lock()
	exceeded := s.capExceeded
	limit := s.outputLimit()
	s.mu.Unlock()
	if exceeded {
		limitErr := outputLimitError{limit: limit}
		appendLogNote(step.LogPath, fmt.Sprintf("\n[%s: stream stopped]\n", limitErr.Error()))
		if errors.Is(err, agents.ErrUncertain) {
			return result, fmt.Errorf("%w: %w", err, limitErr)
		}
		return result, limitErr
	}
	return result, err
}

func (s *stepOutput) observe(event agents.Event) {
	kind := agentEventKind(event.Kind)
	if kind == "" {
		return
	}
	s.mu.Lock()
	if kind == tasks.AgentUsage {
		s.attempt.observe(event)
		s.attempt.usage = &usageObservation{stepID: s.id, step: s.index, usage: event.Usage}
		s.mu.Unlock()
		return
	}
	if s.capExceeded {
		s.mu.Unlock()
		return
	}
	n := eventBytes(event)
	limit := s.outputLimit()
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
	s.attempt.observe(event)
	payload := agentPayload{
		AttemptID: s.attempt.task.AttemptID, StepID: s.id,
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
	if !s.attempt.admit(kind) {
		return
	}
	payload.clip(storage.MaxAgentEventBytes)
	s.pending = append(s.pending, agentObservation{kind, payload})
	s.lastMessage = kind == tasks.AgentMessage
}

func eventBytes(event agents.Event) int {
	return len(event.Text) + len(event.Tool) + len(event.CallID) +
		len(event.Path) + len(event.Change) + len(event.SessionID)
}

func appendLogNote(path, note string) {
	if path == "" {
		return
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return
	}
	defer f.Close()
	_, _ = f.WriteString(note)
}

func (s *stepOutput) flush(ctx context.Context) {
	s.mu.Lock()
	pending := s.pending
	s.pending = nil
	s.mu.Unlock()
	if len(pending) == 0 {
		return
	}
	events := make([]tasks.Event, 0, len(pending))
	for _, observation := range pending {
		events = append(events, observation.payload.event(observation.kind, s.index))
	}
	s.attempt.persist(ctx, events)
}

// event encodes a copy of p, so clipping an oversized payload leaves p intact.
func (p *agentPayload) event(kind tasks.EventKind, step int) tasks.Event {
	bounded := *p
	data, _ := json.Marshal(bounded)
	// Escaping can expand strings. Keep the metadata and trim the observation
	// fields until the encoded payload itself fits.
	for limit := storage.MaxAgentEventBytes / 2; len(data) > storage.MaxAgentEventBytes; limit /= 2 {
		bounded.clip(limit)
		data, _ = json.Marshal(bounded)
		if limit == 0 {
			break
		}
	}
	return tasks.Event{Kind: kind, Step: step, Data: data}
}

func (p *agentPayload) clip(limit int) {
	for _, field := range []*string{&p.Text, &p.Tool, &p.CallID, &p.Path, &p.Change, &p.SessionID} {
		if len(*field) > limit {
			*field = clipAgentField(*field, limit)
			p.Truncated = true
		}
	}
}

func (p *agentPayload) clipText(limit int) string {
	if len(p.Text) > limit {
		p.Truncated = true
		return clipAgentField(p.Text, limit)
	}
	return p.Text
}

func clipAgentField(text string, limit int) string {
	for limit > 0 && !utf8.RuneStart(text[limit]) {
		limit--
	}
	return strings.Clone(text[:limit])
}

func agentEventKind(kind agents.EventKind) tasks.EventKind {
	switch kind {
	case agents.EventMessage:
		return tasks.AgentMessage
	case agents.EventToolCall:
		return tasks.AgentToolCall
	case agents.EventToolResult:
		return tasks.AgentToolResult
	case agents.EventFileChange:
		return tasks.AgentFileChange
	case agents.EventUsage:
		return tasks.AgentUsage
	case agents.EventError:
		return tasks.AgentError
	case agents.EventSession:
		return tasks.AgentSession
	default:
		return ""
	}
}
