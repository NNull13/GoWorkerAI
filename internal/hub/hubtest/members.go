package hubtest

import (
	"context"
	"encoding/json"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/agents"
	"github.com/NNull13/GoWorkerAI/v2/internal/agents/fake"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/checks"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/execution/members"
	"github.com/NNull13/GoWorkerAI/v2/internal/manifest"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

func RoleCatalog() workflows.Catalog {
	return workflows.Catalog{
		Profiles: map[string]workflows.Profile{
			"impl-a": {Adapter: "fake", Access: workflows.AccessEdit},
			"impl-b": {Adapter: "fake-b", Access: workflows.AccessEdit},
			"rev-a":  {Adapter: "fake", Access: workflows.AccessReadOnly},
			"rev-b":  {Adapter: "fake-b", Access: workflows.AccessReadOnly},
			"solo":   {Adapter: "fake", Access: workflows.AccessEditAndRun},
		},
		Team: map[string]workflows.TeamMember{
			"ada": {Name: "ada", Profile: "impl-a", Role: "implementer", MaxParallel: 1},
			"bob": {Name: "bob", Profile: "impl-b", Role: "implementer", MaxParallel: 2},
			"lin": {Name: "lin", Profile: "rev-a", Role: "reviewer", MaxParallel: 1},
			"sam": {Name: "sam", Profile: "rev-b", Role: "reviewer", MaxParallel: 1},
		},
	}
}

// TeamConfig routes each task through a pool of implementers and a pool of
// reviewers. The model names the member so the test agent can tell them apart,
// and the second test adapter makes cross-provider reviews satisfiable.
const TeamConfig = `{
	"apiVersion":"goworker/v1",
	"max_slots":5,
	"projects":{"repo":{"root":"/repo","max_parallel":5,"check":{"argv":["fake-check"]}}},
	"tools":[{"name":"task.submit","kind":"hub","workflows":["route"]}],
	"profiles":{
		"coord":{"adapter":"fake","tools":["task.submit"]},
		"impl-a":{"adapter":"fake","model":"ada","access":"edit"},
		"impl-b":{"adapter":"fake-b","model":"bob","access":"edit"},
		"rev-a":{"adapter":"fake","model":"lin"},
		"rev-b":{"adapter":"fake-b","model":"sam"}
	},
	"team":{
		"pilot":{"profile":"coord","role":"coordinator","description":"Queues work."},
		"ada":{"profile":"impl-a","role":"implementer","description":"Implements."},
		"bob":{"profile":"impl-b","role":"implementer","description":"Implements."},
		"lin":{"profile":"rev-a","role":"reviewer","description":"Reviews."},
		"sam":{"profile":"rev-b","role":"reviewer","description":"Reviews.","max_parallel":2}
	},
	"workflows":{"route":{"projects":["repo"],"steps":[
		{"id":"implement","type":"agent","role":"implementer","check":true},
		{"id":"review","type":"agent","role":"reviewer","cross_provider":true},
		{"id":"gate","type":"approval","of":["implement","review"],"revise":"implement"}
	]}},
	"approvals":{"timeout":"1h"}
}`

type MemberCall struct {
	Task   string
	Member string
	Step   agents.Step
}

// MemberAgents runs agent steps for team tests and tracks how many run at once
// on each member. While holding, every invocation waits for a release.
type MemberAgents struct {
	Mu      sync.Mutex
	running map[string]int
	Peak    map[string]int
	calls   []MemberCall
	Holding atomic.Bool
	// FailChecks is how many more check runs exit with status 1.
	FailChecks atomic.Int32
	started    chan MemberCall
	Release    chan struct{}
}

func NewMemberAgents(holding bool) *MemberAgents {
	m := &MemberAgents{running: map[string]int{}, Peak: map[string]int{}, started: make(chan MemberCall, 16), Release: make(chan struct{})}
	m.Holding.Store(holding)
	return m
}

func (m *MemberAgents) factory(name string, _ agents.Options) (agents.Agent, error) {
	if name == checks.Adapter {
		if m.FailChecks.Add(-1) >= 0 {
			return fake.New(fake.Config{Message: "check failed", ExitCode: 1}), nil
		}
		return fake.New(fake.Config{Message: "check passed"}), nil
	}
	return FuncAgent(func(ctx context.Context, step agents.Step, _ func(agents.Event)) (agents.Result, error) {
		call := MemberCall{Task: filepath.Base(step.Workspace), Member: step.Model, Step: step}
		m.Mu.Lock()
		m.calls = append(m.calls, call)
		m.running[call.Member]++
		m.Peak[call.Member] = max(m.Peak[call.Member], m.running[call.Member])
		m.Mu.Unlock()
		defer func() {
			m.Mu.Lock()
			m.running[call.Member]--
			m.Mu.Unlock()
		}()
		if m.Holding.Load() {
			m.started <- call
			select {
			case <-m.Release:
			case <-ctx.Done():
				return agents.Result{}, ctx.Err()
			}
		} else {
			time.Sleep(2 * time.Millisecond)
		}
		return agents.Result{Message: call.Member + " done", Output: call.Member + " done", SessionID: "sess-" + call.Member}, nil
	}), nil
}

func (m *MemberAgents) All() []MemberCall {
	m.Mu.Lock()
	defer m.Mu.Unlock()
	return slices.Clone(m.calls)
}

func TeamHub(t *testing.T, db storage.Store, dir string, agentsFor *MemberAgents) *hub.Hub {
	t.Helper()
	specs := append(Adapters(), manifest.Adapter{Name: "fake-b"})
	return hub.New(hub.Deps{Store: db, Workspace: &AcceptanceWorkspace{Diff: []byte("changed")}, StateDir: dir, Specs: specs, NewAgent: agentsFor.factory})
}

func SubmitRoute(t *testing.T, h *hub.Hub) tasks.Task {
	t.Helper()
	task, _, err := h.Submit(t.Context(), storage.Request{Workflow: "route", Project: "repo"})
	if err != nil {
		t.Fatal(err)
	}
	return task
}

// WaitForMemberQueue waits until the tasks queued on member ada are want.
func WaitForMemberQueue(t *testing.T, h *hub.Hub, want []string) {
	t.Helper()
	deadline := time.Now().Add(Wait)
	for {
		if got := h.MemberLoad()["ada"].Queued; slices.Equal(got, want) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("queued on ada = %v, want %v", h.MemberLoad()["ada"].Queued, want)
		}
		time.Sleep(time.Millisecond)
	}
}

func ReceiveCall(t *testing.T, m *MemberAgents) MemberCall {
	t.Helper()
	select {
	case call := <-m.started:
		return call
	case <-time.After(Wait):
		t.Fatal("no agent step started")
		return MemberCall{}
	}
}

// Assignments returns the member_assigned data of a task by step index.
func Assignments(t *testing.T, db storage.Reader, id string) map[int][]members.Assignment {
	t.Helper()
	events, err := db.Events(t.Context(), id, tasks.MemberAssigned)
	if err != nil {
		t.Fatal(err)
	}
	out := map[int][]members.Assignment{}
	for _, event := range events {
		var data members.Assignment
		if err := json.Unmarshal(event.Data, &data); err != nil {
			t.Fatal(err)
		}
		out[event.Step] = append(out[event.Step], data)
	}
	return out
}
