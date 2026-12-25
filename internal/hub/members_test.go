package hub

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/agents"
	"github.com/NNull13/GoWorkerAI/v2/internal/agents/fake"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/slots"
	"github.com/NNull13/GoWorkerAI/v2/internal/manifest"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage/sqlite"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

func TestMemberLeaseCoversTheFollowingCheckOnly(t *testing.T) {
	workflow := workflows.Workflow{Steps: []workflows.Step{
		{ID: "implement", Kind: workflows.StepAgent, Role: "implementer"},
		{ID: "implement.check", Kind: workflows.StepCheck},
		{ID: "review", Kind: workflows.StepAgent, Role: "reviewer"},
		{ID: "verify", Kind: workflows.StepCheck},
	}}
	lease := &memberLease{member: "ada", index: 0}
	for index, want := range []bool{true, true, false, false} {
		if got := lease.keeps(workflow, index); got != want {
			t.Errorf("keeps(%d) = %t, want %t", index, got, want)
		}
	}
}

func roleCatalog() workflows.Catalog {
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

func TestMemberCandidatesApplyStickinessAndCrossProvider(t *testing.T) {
	review := workflows.Step{ID: "review", Kind: workflows.StepAgent, Role: "reviewer", CrossProvider: true}
	workflow := workflows.Workflow{Steps: []workflows.Step{
		{ID: "implement", Kind: workflows.StepAgent, Role: "implementer"},
		{ID: "implement.check", Kind: workflows.StepCheck},
		review,
	}}
	names := func(candidates []slots.Candidate) []string {
		var out []string
		for _, c := range candidates {
			out = append(out, c.Name)
		}
		return out
	}
	run := &memberRun{cfg: roleCatalog(), workflow: workflow, assigned: map[int]string{}, models: &modelRun{}}
	all, err := run.candidates(workflow.Steps[0], 0)
	if err != nil || !slices.Equal(names(all), []string{"ada", "bob"}) || all[1].Limit != 2 {
		t.Fatalf("implementers = %+v, %v", all, err)
	}
	if _, err := run.candidates(review, 2); err == nil {
		t.Fatal("cross-provider review without a recorded implementer succeeded")
	}
	run.assigned[0] = "ada"
	if got, err := run.candidates(review, 2); err != nil || !slices.Equal(names(got), []string{"sam"}) {
		t.Fatalf("reviewers after ada = %v, %v", names(got), err)
	}
	run.assigned[0] = "bob"
	if got, err := run.candidates(review, 2); err != nil || !slices.Equal(names(got), []string{"lin"}) {
		t.Fatalf("reviewers after bob = %v, %v", names(got), err)
	}
	// The member that ran a step before runs it again, if it is still eligible.
	run.assigned[0] = "bob"
	if got, _ := run.candidates(workflow.Steps[0], 0); !slices.Equal(names(got), []string{"bob"}) {
		t.Fatalf("sticky implementer = %v", names(got))
	}
	run.assigned[2] = "sam" // same adapter as bob: not eligible, so the pool applies
	if got, _ := run.candidates(review, 2); !slices.Equal(names(got), []string{"lin"}) {
		t.Fatalf("ineligible sticky reviewer = %v", names(got))
	}
	// A profile step that edits counts as the implementer too.
	run.workflow.Steps[0] = workflows.Step{ID: "implement", Kind: workflows.StepAgent, Profile: "solo"}
	if got, _ := run.candidates(review, 2); !slices.Equal(names(got), []string{"sam"}) {
		t.Fatalf("reviewers after a fake profile = %v", names(got))
	}
	run.workflow.Steps[0].Profile = "rev-a" // read-only: not an edit step
	if _, err := run.candidates(review, 2); err == nil {
		t.Fatal("cross-provider review without an edit step succeeded")
	}
	if _, err := run.candidates(workflows.Step{ID: "x", Kind: workflows.StepAgent, Role: "missing"}, 0); err == nil {
		t.Fatal("unknown role has candidates")
	}
}

func TestMemberSkipExhausted(t *testing.T) {
	now := time.Now().UTC()
	cfg := roleCatalog()
	cfg.Profiles["rev-c"] = workflows.Profile{Adapter: "fake-b", Model: "m1", Models: []string{"m1", "m2"}, Access: workflows.AccessReadOnly}
	cfg.Team["zed"] = workflows.TeamMember{Name: "zed", Profile: "rev-c", Role: "reviewer", MaxParallel: 1}
	lin, sam, zed := slots.Candidate{Name: "lin", Limit: 1}, slots.Candidate{Name: "sam", Limit: 1}, slots.Candidate{Name: "zed", Limit: 1}
	limit := func(provider, model, reason string, renews time.Time) storage.ProviderQuota {
		return storage.ProviderQuota{Provider: provider, Model: model, ExhaustedAt: now, RenewsAt: renews, Reason: reason}
	}
	tests := []struct {
		name        string
		quotas      []storage.ProviderQuota
		remembered  bool
		storeErr    error
		candidates  []slots.Candidate
		want        []slots.Candidate
		wantSkipped []memberSkip
	}{
		{
			name:       "no quota pause",
			candidates: []slots.Candidate{lin, sam},
			want:       []slots.Candidate{lin, sam},
		},
		{
			name:        "exhausted provider is skipped",
			quotas:      []storage.ProviderQuota{limit("fake-b", "", "provider_limit", now.Add(135*time.Hour))},
			candidates:  []slots.Candidate{lin, sam},
			want:        []slots.Candidate{lin},
			wantSkipped: []memberSkip{{Member: "sam", Reason: "provider_limit"}},
		},
		{
			name:        "retry window in memory is skipped",
			remembered:  true,
			candidates:  []slots.Candidate{lin, sam},
			want:        []slots.Candidate{sam},
			wantSkipped: []memberSkip{{Member: "lin", Reason: "retry_window"}},
		},
		{
			name: "all exhausted keeps every candidate",
			quotas: []storage.ProviderQuota{
				limit("fake", "", "provider_limit", now.Add(time.Hour)),
				limit("fake-b", "", "provider_limit", now.Add(2*time.Hour)),
			},
			candidates: []slots.Candidate{lin, sam},
			want:       []slots.Candidate{lin, sam},
		},
		{
			name:       "single exhausted candidate is kept",
			quotas:     []storage.ProviderQuota{limit("fake-b", "", "provider_limit", now.Add(time.Hour))},
			candidates: []slots.Candidate{sam},
			want:       []slots.Candidate{sam},
		},
		{
			name:       "store error keeps every candidate",
			storeErr:   errors.New("store down"),
			candidates: []slots.Candidate{lin, sam},
			want:       []slots.Candidate{lin, sam},
		},
		{
			name:       "one exhausted model leaves the member eligible",
			quotas:     []storage.ProviderQuota{limit("fake-b", "m1", "provider_limit", now.Add(time.Hour))},
			candidates: []slots.Candidate{lin, zed},
			want:       []slots.Candidate{lin, zed},
		},
		{
			name: "every model exhausted skips the member",
			quotas: []storage.ProviderQuota{
				limit("fake-b", "m1", "provider_limit", now.Add(time.Hour)),
				limit("fake-b", "m2", "provider_limit", now.Add(time.Hour)),
			},
			candidates:  []slots.Candidate{lin, zed},
			want:        []slots.Candidate{lin},
			wantSkipped: []memberSkip{{Member: "zed", Reason: "provider_limit"}},
		},
		{
			name:       "resumed quota is eligible again",
			quotas:     []storage.ProviderQuota{limit("fake-b", "", "provider_limit", now.Add(-time.Minute))},
			candidates: []slots.Candidate{lin, sam},
			want:       []slots.Candidate{lin, sam},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			db := &quotaStore{Store: openTestStore(t), rows: tt.quotas, err: tt.storeErr}
			run := &memberRun{hub: New(Deps{Store: db, Now: func() time.Time { return now }}), cfg: cfg}
			if tt.remembered {
				run.hub.markModelQuota("fake", "", errors.New("rate limited"))
			}
			got, skipped := run.skipExhausted(t.Context(), tt.candidates)
			if !slices.Equal(got, tt.want) || !slices.Equal(skipped, tt.wantSkipped) {
				t.Fatalf("candidates = %+v, skipped = %+v, want %+v, %+v", got, skipped, tt.want, tt.wantSkipped)
			}
		})
	}
}

func TestRoleAssignmentRecordsSkippedMembers(t *testing.T) {
	const reviewStep = 2 // the review step of route, as recorded in member_assigned
	const crossProvider = `,"cross_provider":true`
	if !strings.Contains(teamConfig, crossProvider) {
		t.Fatal("teamConfig no longer sets cross_provider on the review step")
	}
	reviewers := strings.Replace(teamConfig, crossProvider, "", 1)
	tests := []struct {
		name       string
		exhausted  []string
		wantMember string
		wantSkips  []memberSkip
	}{
		{
			name:       "exhausted member is skipped",
			exhausted:  []string{"fake"},
			wantMember: "sam",
			wantSkips:  []memberSkip{{Member: "lin", Reason: "provider_limit"}},
		},
		{
			name:       "all exhausted keeps the choice",
			exhausted:  []string{"fake", "fake-b"},
			wantMember: "lin",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			now := time.Now().UTC()
			db := &quotaStore{Store: openTestStore(t)}
			for _, provider := range tt.exhausted {
				db.rows = append(db.rows, storage.ProviderQuota{Provider: provider, ExhaustedAt: now, RenewsAt: now.Add(time.Hour), Reason: "provider_limit"})
			}
			h := teamHub(t, db, t.TempDir(), newMemberAgents(false))
			startHub(t, h)
			if _, err := h.Publish(t.Context(), []byte(reviewers), "none", true); err != nil {
				t.Fatal(err)
			}
			task := submitRoute(t, h)
			waitForApprovals(t, db, 1)
			got := assignments(t, db, task.ID)[reviewStep]
			if len(got) != 1 || got[0].Member != tt.wantMember || !slices.Equal(got[0].Skipped, tt.wantSkips) {
				t.Fatalf("review assignments = %+v, want member %s skipping %+v", got, tt.wantMember, tt.wantSkips)
			}
		})
	}
}

// A pause stored by a task, not a stubbed row, is what moves the next role step
// to another member, also in a hub that has nothing in memory.
func TestRoleStepAvoidsMemberPausedByAnEarlierTask(t *testing.T) {
	const reviewStep = 2
	db := openTestStore(t)
	agentsFor := newMemberAgents(false)
	h := teamHub(t, db, t.TempDir(), agentsFor)
	inner := h.newAgent
	h.newAgent = func(name string, options agents.Options) (agents.Agent, error) {
		agent, err := inner(name, options)
		if err != nil || name == checkAdapter {
			return agent, err
		}
		return funcAgent(func(ctx context.Context, step agents.Step, emit func(agents.Event)) (agents.Result, error) {
			if step.Model == "lin" {
				return agents.Result{}, &agents.QuotaError{ResumeAt: time.Now().Add(135 * time.Hour)}
			}
			return agent.Run(ctx, step, emit)
		}), nil
	}
	startHub(t, h)
	reviewers := strings.Replace(teamConfig, `,"cross_provider":true`, "", 1)
	if _, err := h.Publish(t.Context(), []byte(reviewers), "none", true); err != nil {
		t.Fatal(err)
	}
	first := submitRoute(t, h)
	waitForStatus(t, db, first.ID, tasks.Paused)
	second := submitRoute(t, h)
	waitForApprovals(t, db, 1)
	want := []memberSkip{{Member: "lin", Reason: "provider_limit"}}
	got := assignments(t, db, second.ID)[reviewStep]
	if len(got) != 1 || got[0].Member != "sam" || !slices.Equal(got[0].Skipped, want) {
		t.Fatalf("review assignments = %+v, want sam skipping %+v", got, want)
	}

	restarted := &memberRun{hub: New(Deps{Store: db}), cfg: workflows.Catalog{
		Profiles: map[string]workflows.Profile{"rev-a": {Adapter: "fake", Model: "lin"}, "rev-b": {Adapter: "fake-b", Model: "sam"}},
		Team:     map[string]workflows.TeamMember{"lin": {Profile: "rev-a"}, "sam": {Profile: "rev-b"}},
	}}
	open, skipped := restarted.skipExhausted(t.Context(), []slots.Candidate{{Name: "lin"}, {Name: "sam"}})
	if !slices.Equal(open, []slots.Candidate{{Name: "sam"}}) || !slices.Equal(skipped, want) {
		t.Fatalf("after restart candidates = %+v, skipped = %+v", open, skipped)
	}
}

// teamConfig routes each task through a pool of implementers and a pool of
// reviewers. The model names the member so the test agent can tell them apart,
// and the second test adapter makes cross-provider reviews satisfiable.
const teamConfig = `{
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

// queueConfig has a single implementer that runs one task at a time.
const queueConfig = `{
	"apiVersion":"goworker/v1",
	"max_slots":4,
	"projects":{"repo":{"root":"/repo","max_parallel":4}},
	"tools":[{"name":"task.submit","kind":"hub","workflows":["route"]}],
	"profiles":{
		"coord":{"adapter":"fake","tools":["task.submit"]},
		"impl":{"adapter":"fake","model":"ada","access":"edit"}
	},
	"team":{
		"pilot":{"profile":"coord","role":"coordinator","description":"Queues work."},
		"ada":{"profile":"impl","role":"implementer","description":"Implements."}
	},
	"workflows":{"route":{"projects":["repo"],"steps":[
		{"id":"implement","type":"agent","role":"implementer"},
		{"id":"gate","type":"approval","of":["implement"]}
	]}},
	"approvals":{"timeout":"1h"}
}`

type memberCall struct {
	task   string
	member string
	step   agents.Step
}

// memberAgents runs agent steps for team tests and tracks how many run at once
// on each member. While holding, every invocation waits for a release.
type memberAgents struct {
	mu      sync.Mutex
	running map[string]int
	peak    map[string]int
	calls   []memberCall
	holding atomic.Bool
	// failChecks is how many more check runs exit with status 1.
	failChecks atomic.Int32
	started    chan memberCall
	release    chan struct{}
}

func newMemberAgents(holding bool) *memberAgents {
	m := &memberAgents{running: map[string]int{}, peak: map[string]int{}, started: make(chan memberCall, 16), release: make(chan struct{})}
	m.holding.Store(holding)
	return m
}

func (m *memberAgents) factory(name string, _ agents.Options) (agents.Agent, error) {
	if name == checkAdapter {
		if m.failChecks.Add(-1) >= 0 {
			return fake.New(fake.Config{Message: "check failed", ExitCode: 1}), nil
		}
		return fake.New(fake.Config{Message: "check passed"}), nil
	}
	return funcAgent(func(ctx context.Context, step agents.Step, _ func(agents.Event)) (agents.Result, error) {
		call := memberCall{task: filepath.Base(step.Workspace), member: step.Model, step: step}
		m.mu.Lock()
		m.calls = append(m.calls, call)
		m.running[call.member]++
		m.peak[call.member] = max(m.peak[call.member], m.running[call.member])
		m.mu.Unlock()
		defer func() {
			m.mu.Lock()
			m.running[call.member]--
			m.mu.Unlock()
		}()
		if m.holding.Load() {
			m.started <- call
			select {
			case <-m.release:
			case <-ctx.Done():
				return agents.Result{}, ctx.Err()
			}
		} else {
			time.Sleep(2 * time.Millisecond)
		}
		return agents.Result{Message: call.member + " done", Output: call.member + " done", SessionID: "sess-" + call.member}, nil
	}), nil
}

func (m *memberAgents) all() []memberCall {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.calls)
}

func teamHub(t *testing.T, db storage.Store, dir string, agentsFor *memberAgents) *Hub {
	t.Helper()
	specs := append(testAdapters(), manifest.Adapter{Name: "fake-b"})
	return New(Deps{Store: db, Workspace: &acceptanceWorkspace{diff: []byte("changed")}, StateDir: dir, Specs: specs, NewAgent: agentsFor.factory})
}

func submitRoute(t *testing.T, h *Hub) tasks.Task {
	t.Helper()
	task, _, err := h.Submit(t.Context(), storage.Request{Workflow: "route", Project: "repo"})
	if err != nil {
		t.Fatal(err)
	}
	return task
}

// waitForMemberQueue waits until the tasks queued on member ada are want.
func waitForMemberQueue(t *testing.T, h *Hub, want []string) {
	t.Helper()
	deadline := time.Now().Add(testWait)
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

func receiveCall(t *testing.T, m *memberAgents) memberCall {
	t.Helper()
	select {
	case call := <-m.started:
		return call
	case <-time.After(testWait):
		t.Fatal("no agent step started")
		return memberCall{}
	}
}

// assignments returns the member_assigned data of a task by step index.
func assignments(t *testing.T, db storage.Reader, id string) map[int][]memberAssignment {
	t.Helper()
	events, err := db.Events(t.Context(), id, tasks.MemberAssigned)
	if err != nil {
		t.Fatal(err)
	}
	out := map[int][]memberAssignment{}
	for _, event := range events {
		var data memberAssignment
		if err := json.Unmarshal(event.Data, &data); err != nil {
			t.Fatal(err)
		}
		out[event.Step] = append(out[event.Step], data)
	}
	return out
}

func TestRoleStepsRunFiveTasksWithinMemberLimitsAndCrossProvider(t *testing.T) {
	db := openTestStore(t)
	agentsFor := newMemberAgents(false)
	h := teamHub(t, db, t.TempDir(), agentsFor)
	startHub(t, h)
	if _, err := h.Publish(t.Context(), []byte(teamConfig), "none", true); err != nil {
		t.Fatal(err)
	}
	var submitted []tasks.Task
	for range 5 {
		submitted = append(submitted, submitRoute(t, h))
	}
	approvals := waitForApprovals(t, db, 5)
	agentsFor.mu.Lock()
	peak := maps.Clone(agentsFor.peak)
	agentsFor.mu.Unlock()
	limits := map[string]int{"ada": 1, "bob": 1, "lin": 1, "sam": 2}
	for member, n := range peak {
		if n > limits[member] {
			t.Errorf("member %s ran %d steps at once, limit %d", member, n, limits[member])
		}
	}
	adapters := map[string]string{"ada": "fake", "bob": "fake-b", "lin": "fake", "sam": "fake-b"}
	for _, task := range submitted {
		got := assignments(t, db, task.ID)
		implement, review := got[0], got[2]
		if len(implement) != 1 || len(review) != 1 || implement[0].Provider != adapters[implement[0].Member] ||
			review[0].Provider == implement[0].Provider || review[0].Profile == "" {
			t.Fatalf("task %s assignments = %+v", task.ID, got)
		}
		steps, err := db.TaskSteps(t.Context(), task.ID)
		if err != nil || len(steps) != 2 || steps[0].Member != implement[0].Member || steps[0].Profile != implement[0].Profile ||
			steps[1].Member != review[0].Member || steps[1].Provider != review[0].Provider {
			t.Fatalf("task %s usage = %+v, %v", task.ID, steps, err)
		}
	}
	for _, item := range approvals {
		if _, err := h.Decide(t.Context(), item.ID, item.Hash, tasks.Approve, ""); err != nil {
			t.Fatal(err)
		}
	}
	for _, task := range submitted {
		waitForStatus(t, db, task.ID, tasks.Succeeded)
	}
	if load := h.MemberLoad(); len(load) != 0 {
		t.Fatalf("member load after the run = %+v", load)
	}
}

func TestMemberQueueServesWaitingTasksBySeqAndCancelRemovesAWaiter(t *testing.T) {
	db := openTestStore(t)
	agentsFor := newMemberAgents(true)
	h := teamHub(t, db, t.TempDir(), agentsFor)
	startHub(t, h)
	if _, err := h.Publish(t.Context(), []byte(queueConfig), "none", true); err != nil {
		t.Fatal(err)
	}
	first := submitRoute(t, h)
	if call := receiveCall(t, agentsFor); call.task != first.ID || call.member != "ada" {
		t.Fatalf("first call = %+v", call)
	}
	second, third, fourth := submitRoute(t, h), submitRoute(t, h), submitRoute(t, h)
	waitForMemberQueue(t, h, []string{second.ID, third.ID, fourth.ID})
	if load := h.MemberLoad()["ada"]; !slices.Equal(load.Running, []string{first.ID}) {
		t.Fatalf("running = %v", load.Running)
	}
	waiting, err := db.Get(t.Context(), second.ID)
	if err != nil || waiting.Status != tasks.Running || waiting.Step != 0 {
		t.Fatalf("waiting task = %+v, %v", waiting, err)
	}
	// The waiter joins the queue before its member_queued event is written.
	queued := waitForEvents(t, db, second.ID, tasks.MemberQueued, 1)
	if len(queued) != 1 || string(queued[0].Data) != `{"role":"implementer","position":1}` {
		t.Fatalf("member_queued = %+v", queued)
	}
	if err := h.Cancel(t.Context(), third.ID); err != nil {
		t.Fatal(err)
	}
	waitForStatus(t, db, third.ID, tasks.Cancelled)
	waitForMemberQueue(t, h, []string{second.ID, fourth.ID})
	order := []string{first.ID}
	for range 3 {
		agentsFor.release <- struct{}{}
		if len(order) < 3 {
			order = append(order, receiveCall(t, agentsFor).task)
		}
	}
	if want := []string{first.ID, second.ID, fourth.ID}; !slices.Equal(order, want) {
		t.Fatalf("service order = %v, want %v", order, want)
	}
	waitForApprovals(t, db, 3)
	if got := assignments(t, db, third.ID); len(got) != 0 {
		t.Fatalf("cancelled waiter was assigned: %+v", got)
	}
}

func TestRevisionRerunsOnTheSameMemberAndSession(t *testing.T) {
	db := openTestStore(t)
	agentsFor := newMemberAgents(true)
	h := teamHub(t, db, t.TempDir(), agentsFor)
	startHub(t, h)
	// Exercise the default revision of the last agent before the gate.
	config := strings.Replace(teamConfig, `{"id":"review","type":"agent","role":"reviewer","cross_provider":true},`, "", 1)
	config = strings.Replace(config, `"of":["implement","review"],"revise":"implement"`, `"of":["implement"]`, 1)
	if _, err := h.Publish(t.Context(), []byte(config), "none", true); err != nil {
		t.Fatal(err)
	}
	first := submitRoute(t, h)
	if call := receiveCall(t, agentsFor); call.member != "ada" {
		t.Fatalf("first implementer = %+v", call)
	}
	second := submitRoute(t, h)
	if call := receiveCall(t, agentsFor); call.task != second.ID || call.member != "bob" {
		t.Fatalf("second implementer = %+v, want bob while ada is busy", call)
	}
	agentsFor.holding.Store(false)
	agentsFor.release <- struct{}{}
	agentsFor.release <- struct{}{}
	waitForApprovals(t, db, 2)
	var gate tasks.Approval
	items, err := db.Approvals(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range items {
		if item.TaskID == second.ID {
			gate = item
		}
	}
	// Both implementers are free now, and ada comes first by name: only
	// stickiness sends the revision back to bob.
	if _, err := h.RequestChanges(t.Context(), gate.ID, gate.Hash, "rename it"); err != nil {
		t.Fatal(err)
	}
	nextFor := func() tasks.Approval {
		deadline := time.Now().Add(testWait)
		for {
			items, err := db.Approvals(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			for _, item := range items {
				if item.TaskID == second.ID && item.ID != gate.ID {
					return item
				}
			}
			if time.Now().After(deadline) {
				t.Fatal("no new approval after the revision")
			}
			time.Sleep(5 * time.Millisecond)
		}
	}
	nextFor()
	got := assignments(t, db, second.ID)
	if len(got[0]) != 2 || got[0][0].Member != "bob" || got[0][1].Member != "bob" {
		t.Fatalf("assignments = %+v", got)
	}
	var rerun *memberCall
	for _, call := range agentsFor.all() {
		if call.task == second.ID && strings.Contains(call.step.Prompt, "rename it") {
			rerun = &call
		}
	}
	if rerun == nil || rerun.member != "bob" || rerun.step.Session != "sess-bob" {
		t.Fatalf("revision call = %+v", rerun)
	}
	if got := assignments(t, db, first.ID); len(got[0]) != 1 || got[0][0].Member != "ada" {
		t.Fatalf("first task assignments = %+v", got)
	}
}

func TestRevisionKeepsTheReviewerAndItsCrossProviderPeer(t *testing.T) {
	db := openTestStore(t)
	agentsFor := newMemberAgents(false)
	h := teamHub(t, db, t.TempDir(), agentsFor)
	startHub(t, h)
	if _, err := h.Publish(t.Context(), []byte(teamConfig), "none", true); err != nil {
		t.Fatal(err)
	}
	task := submitRoute(t, h)
	gate := waitForApprovals(t, db, 1)[0]
	if _, err := h.RequestChanges(t.Context(), gate.ID, gate.Hash, "again"); err != nil {
		t.Fatal(err)
	}
	nextApproval(t, db, gate.ID)
	got := assignments(t, db, task.ID)
	// ada (fake) implements first by name, so the fake-b reviewer sam audits.
	if len(got[0]) != 2 || got[0][0].Member != "ada" || got[0][1].Member != "ada" ||
		len(got[2]) != 2 || got[2][0].Member != "sam" || got[2][1].Member != "sam" {
		t.Fatalf("assignments = %+v", got)
	}
}

func TestMemberQueueOrderSurvivesARestart(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "state.db")
	db, err := sqlite.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	h := teamHub(t, db, dir, newMemberAgents(false))
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- h.Run(ctx) }()
	<-h.Ready()
	if _, err := h.Publish(t.Context(), []byte(queueConfig), "none", true); err != nil {
		t.Fatal(err)
	}
	var submitted []tasks.Task
	for range 3 {
		submitted = append(submitted, submitRoute(t, h))
	}
	gates := waitForApprovals(t, db, 3)
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	// Ask for changes newest first while the daemon is down.
	slices.SortFunc(gates, func(a, b tasks.Approval) int { return strings.Compare(b.TaskID, a.TaskID) })
	for _, gate := range gates {
		if _, err := h.RequestChanges(t.Context(), gate.ID, gate.Hash, "again"); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err = sqlite.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	agentsFor := newMemberAgents(true)
	h = teamHub(t, db, dir, agentsFor)
	startHub(t, h)
	running := receiveCall(t, agentsFor).task
	var rest []string
	for _, task := range submitted {
		if task.ID != running {
			rest = append(rest, task.ID)
		}
	}
	waitForMemberQueue(t, h, rest)
	order := []string{running}
	for range 3 {
		agentsFor.release <- struct{}{}
		if len(order) < 3 {
			order = append(order, receiveCall(t, agentsFor).task)
		}
	}
	if want := append([]string{running}, rest...); !slices.Equal(order, want) {
		t.Fatalf("service order after restart = %v, want %v", order, want)
	}
	waitForApprovals(t, db, 3)
}

func TestCheckRepairRunsOnTheHeldMember(t *testing.T) {
	db := openTestStore(t)
	agentsFor := newMemberAgents(false)
	agentsFor.failChecks.Store(1)
	h := teamHub(t, db, t.TempDir(), agentsFor)
	startHub(t, h)
	config := strings.Replace(teamConfig, `"check":true`, `"check":true,"max_fix_attempts":1`, 1)
	if _, err := h.Publish(t.Context(), []byte(config), "none", true); err != nil {
		t.Fatal(err)
	}
	task := submitRoute(t, h)
	waitForApprovals(t, db, 1)
	var members []string
	for _, call := range agentsFor.all() {
		members = append(members, call.member)
	}
	if want := []string{"ada", "ada", "sam"}; !slices.Equal(members, want) {
		t.Fatalf("agent runs = %v, want %v", members, want)
	}
	if got := assignments(t, db, task.ID); len(got[0]) != 1 || got[0][0].Member != "ada" || len(got[2]) != 1 {
		t.Fatalf("assignments = %+v, want one per step", got)
	}
}
