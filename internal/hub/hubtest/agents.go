package hubtest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/agents"
	"github.com/NNull13/GoWorkerAI/v2/internal/agents/command"
	"github.com/NNull13/GoWorkerAI/v2/internal/agents/fake"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/checks"
	"github.com/NNull13/GoWorkerAI/v2/internal/platform/process"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage/sqlite"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	"github.com/NNull13/GoWorkerAI/v2/internal/workspaces"
)

type FuncAgent func(ctx context.Context, step agents.Step, sink func(agents.Event)) (agents.Result, error)

func (f FuncAgent) Run(ctx context.Context, step agents.Step, sink func(agents.Event)) (agents.Result, error) {
	return f(ctx, step, sink)
}

func OpenCapTestTask(t *testing.T) (*sqlite.Store, *hub.Hub, tasks.Task) {
	t.Helper()
	ctx := context.Background()
	db, err := sqlite.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	rev, err := db.Publish(ctx, "none", []byte("{}"), storage.DispatchLimits{MaxSlots: 1})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Submit(ctx, rev.ID, storage.Request{Workflow: "demo", Project: "repo", Signature: Signature}); err != nil {
		t.Fatal(err)
	}
	task, err := db.Claim(ctx)
	if err != nil {
		t.Fatal(err)
	}
	return db, hub.New(hub.Deps{Store: db, StateDir: t.TempDir()}), task
}

type FailingDeliverWorkspace struct{ workspaces.Workspace }

func (FailingDeliverWorkspace) Base(context.Context, string, string, string) (string, error) {
	return "", errors.New("name already taken")
}

// FullStore fails to store the end of an attempt while full is positive.
type FullStore struct {
	storage.Store
	Full  int
	Tried chan struct{}
}

func (s *FullStore) Finish(ctx context.Context, id, attempt string, status tasks.Status, reason string, delivery tasks.Delivery, usage ...storage.StepUsage) error {
	s.Tried <- struct{}{}
	if s.Full != 0 {
		s.Full--
		return errors.New("database or disk is full")
	}
	return s.Store.Finish(ctx, id, attempt, status, reason, delivery, usage...)
}

const QuotaConfig = `{
	"apiVersion":"goworker/v1",
	"projects":{"repo":{"root":"/repo","check":{"argv":["fake-check"]}},"other":{"root":"/other"}},
	"profiles":{"agent":{"adapter":"fake"}},
	"workflows":{"demo":{"projects":["repo","other"],"steps":[
		{"id":"implement","type":"agent","profile":"agent"}
	]}},
	"approvals":{"timeout":"1h"}
}`

// QuotaAgents hits a usage limit on its first run and then succeeds, keeping
// the session each run was asked to continue.
type QuotaAgents struct {
	Mu       sync.Mutex
	Runs     int
	ResumeAt time.Time
	Sessions []string
}

func (q *QuotaAgents) Factory(string, agents.Options) (agents.Agent, error) {
	q.Mu.Lock()
	defer q.Mu.Unlock()
	q.Runs++
	cfg := fake.Config{Message: "done", SessionID: "sess-1"}
	if q.Runs == 1 {
		cfg.Quota = &agents.QuotaError{ResumeAt: q.ResumeAt, Message: "weekly limit"}
	}
	return sessionSpy{inner: fake.New(cfg), seen: q}, nil
}

type sessionSpy struct {
	inner agents.Agent
	seen  *QuotaAgents
}

func (s sessionSpy) Run(ctx context.Context, step agents.Step, sink func(agents.Event)) (agents.Result, error) {
	s.seen.Mu.Lock()
	s.seen.Sessions = append(s.seen.Sessions, step.Session)
	s.seen.Mu.Unlock()
	return s.inner.Run(ctx, step, sink)
}

// StepLog keeps every step the hub asked an agent to run, in order.
type StepLog struct {
	mu    sync.Mutex
	steps []loggedStep
	Hang  atomic.Bool // agents started while set block until their context ends
	// FailChecks is how many more check runs exit with status 1.
	FailChecks atomic.Int32
}

type loggedStep struct {
	Adapter string
	Step    agents.Step
}

func (l *StepLog) factory(name string, _ agents.Options) (agents.Agent, error) {
	cfg := fake.Config{Message: name + " done", SessionID: "sess-1", Hang: l.Hang.Load()}
	if name == checks.Adapter && l.FailChecks.Add(-1) >= 0 {
		cfg.ExitCode = 1
	}
	return LoggingAgent{Inner: fake.New(cfg), Name: name, Log: l}, nil
}

func (l *StepLog) All() []loggedStep {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]loggedStep(nil), l.steps...)
}

type LoggingAgent struct {
	Inner agents.Agent
	Name  string
	Log   *StepLog
}

func (a LoggingAgent) Run(ctx context.Context, step agents.Step, sink func(agents.Event)) (agents.Result, error) {
	a.Log.mu.Lock()
	a.Log.steps = append(a.Log.steps, loggedStep{a.Name, step})
	a.Log.mu.Unlock()
	return a.Inner.Run(ctx, step, sink)
}

func RevisionHub(t *testing.T, db storage.Store, dir string, log *StepLog, now func() time.Time) *hub.Hub {
	t.Helper()
	ws := &AcceptanceWorkspace{Diff: []byte("original")}
	return hub.New(hub.Deps{Store: db, Workspace: ws, StateDir: dir, Specs: Adapters(), NewAgent: log.factory, Now: now})
}

type checkFixWorkspace struct{ StubWorkspace }

func (checkFixWorkspace) Ensure(_ context.Context, _, path, _, _ string) (string, error) {
	return "", os.MkdirAll(path, 0o700)
}

func (checkFixWorkspace) Evidence(_ context.Context, _, path, _, _ string) ([]byte, error) {
	return os.ReadFile(filepath.Join(path, "result"))
}

type CheckFixAgent struct {
	calls    int
	original string
	Fix      string
	Entered  chan struct{}
}

func (a *CheckFixAgent) Run(ctx context.Context, step agents.Step, sink func(agents.Event)) (agents.Result, error) {
	a.calls++
	message := "broken"
	if a.calls == 1 {
		a.original = step.Prompt
	} else {
		if step.Session != "" {
			return agents.Result{}, fmt.Errorf("fix attempt received session %q", step.Session)
		}
		message = a.Fix
		prefix := a.original + "\n\nThe project check failed."
		_, suffix, _ := strings.Cut(step.Prompt, "Check output (JSON string):\n")
		var diagnostic string
		if !strings.HasPrefix(step.Prompt, prefix) || json.Unmarshal([]byte(suffix), &diagnostic) != nil ||
			len(diagnostic) > process.OutputLimit || !strings.Contains(diagnostic, "check: broken") ||
			!strings.Contains(step.Prompt, "without making unrelated changes") {
			return agents.Result{}, fmt.Errorf("unexpected fix prompt: %q", step.Prompt)
		}
		if a.Entered != nil {
			close(a.Entered)
			return fake.New(fake.Config{Hang: true}).Run(ctx, step, sink)
		}
	}
	if err := os.WriteFile(filepath.Join(step.Workspace, "result"), []byte(message+"\n"), 0o600); err != nil {
		return agents.Result{}, err
	}
	return fake.New(fake.Config{Message: "agent: " + message, SessionID: "fix-session"}).Run(ctx, step, sink)
}

func StartCheckFixManifest(t *testing.T, agent *CheckFixAgent, cfg string) (*hub.Hub, storage.Store, tasks.Task) {
	t.Helper()
	db := OpenStore(t)
	h := hub.New(hub.Deps{
		Store: db, Workspace: checkFixWorkspace{}, StateDir: t.TempDir(), Specs: Adapters(),
		NewAgent: func(name string, options agents.Options) (agents.Agent, error) {
			switch name {
			case agents.Fake:
				return agent, nil
			case checks.Adapter:
				return command.New(options.Argv)
			default:
				return nil, fmt.Errorf("unexpected adapter %q", name)
			}
		},
	})
	StartHub(t, h)
	cfg = strings.Replace(cfg, `"fake-check"`, `"/bin/sh","-c","printf '%04096d\n' 0; printf 'check: '; cat result; test \"$(cat result)\" = fixed"`, 1)
	if _, err := h.Publish(t.Context(), []byte(cfg), "none", false); err != nil {
		t.Fatal(err)
	}
	task, _, err := h.Submit(t.Context(), storage.Request{Workflow: "demo", Project: "repo"})
	if err != nil {
		t.Fatal(err)
	}
	return h, db, task
}

const (
	IncompleteReport = "Still working.\n```json\n{\"status\":\"incomplete\"}\n```"
	DoneReport       = "Finished.\n```json\n{\"status\":\"done\",\"summary\":\"ok\"}\n```"
)

// ReworkConfig is implement (with its check), a read-only review whose
// verdict "changes" sends the work back, and an approval of both.
func ReworkConfig(maxRounds int) string {
	return fmt.Sprintf(`{
	"apiVersion":"goworker/v1",
	"projects":{"repo":{"root":"/repo","check":{"argv":["fake-check"]}}},
	"profiles":{"dev":{"adapter":"fake","access":"edit"},"reviewer":{"adapter":"fake","access":"read_only"}},
	"workflows":{"demo":{"projects":["repo"],"steps":[
		{"id":"implement","type":"agent","profile":"dev","prompt":"Implement.","check":true},
		{"id":"review","type":"agent","profile":"reviewer","prompt":"Review.","output":{"fields":[
			{"name":"verdict","type":"string","required":true,"max_bytes":10,"enum":["approve","changes"]},
			{"name":"findings","type":"string","max_bytes":200}]},
			"rework":{"step":"implement","when":{"field":"verdict","equals":"changes"},"max_rounds":%d}},
		{"id":"gate","type":"approval","of":["implement","review"],"revise":"implement"}
	]}},
	"approvals":{"timeout":"1h"}
}`, maxRounds)
}

func Implemented() fake.Config { return Reply("Implemented.", "", 1) }

func Verdict(value, findings string) fake.Config {
	return Reply(fmt.Sprintf("Reviewed.\n```json\n{\"verdict\":%q,\"findings\":%q}\n```", value, findings), "", 1)
}

type AgentFunc func(context.Context, agents.Step, func(agents.Event)) (agents.Result, error)

func (f AgentFunc) Run(ctx context.Context, step agents.Step, sink func(agents.Event)) (agents.Result, error) {
	return f(ctx, step, sink)
}
