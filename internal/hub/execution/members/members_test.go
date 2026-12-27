package members_test

import (
	"context"
	"errors"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/agents"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/checks"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/execution/members"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/execution/models"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/hubtest"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/slots"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage/sqlite"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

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
	run := &members.Run{Cfg: hubtest.RoleCatalog(), Workflow: workflow, Assigned: map[int]string{}, Models: &models.Run{}}
	all, err := run.Candidates(workflow.Steps[0], 0)
	if err != nil || !slices.Equal(names(all), []string{"ada", "bob"}) || all[1].Limit != 2 {
		t.Fatalf("implementers = %+v, %v", all, err)
	}
	if _, err := run.Candidates(review, 2); err == nil {
		t.Fatal("cross-provider review without a recorded implementer succeeded")
	}
	run.Assigned[0] = "ada"
	if got, err := run.Candidates(review, 2); err != nil || !slices.Equal(names(got), []string{"sam"}) {
		t.Fatalf("reviewers after ada = %v, %v", names(got), err)
	}
	run.Assigned[0] = "bob"
	if got, err := run.Candidates(review, 2); err != nil || !slices.Equal(names(got), []string{"lin"}) {
		t.Fatalf("reviewers after bob = %v, %v", names(got), err)
	}
	// The member that ran a step before runs it again, if it is still eligible.
	run.Assigned[0] = "bob"
	if got, _ := run.Candidates(workflow.Steps[0], 0); !slices.Equal(names(got), []string{"bob"}) {
		t.Fatalf("sticky implementer = %v", names(got))
	}
	run.Assigned[2] = "sam" // same adapter as bob: not eligible, so the pool applies
	if got, _ := run.Candidates(review, 2); !slices.Equal(names(got), []string{"lin"}) {
		t.Fatalf("ineligible sticky reviewer = %v", names(got))
	}
	// A profile step that edits counts as the implementer too.
	run.Workflow.Steps[0] = workflows.Step{ID: "implement", Kind: workflows.StepAgent, Profile: "solo"}
	if got, _ := run.Candidates(review, 2); !slices.Equal(names(got), []string{"sam"}) {
		t.Fatalf("reviewers after a fake profile = %v", names(got))
	}
	run.Workflow.Steps[0].Profile = "rev-a" // read-only: not an edit step
	if _, err := run.Candidates(review, 2); err == nil {
		t.Fatal("cross-provider review without an edit step succeeded")
	}
	if _, err := run.Candidates(workflows.Step{ID: "x", Kind: workflows.StepAgent, Role: "missing"}, 0); err == nil {
		t.Fatal("unknown role has candidates")
	}
}

func TestMemberSkipExhausted(t *testing.T) {
	now := time.Now().UTC()
	cfg := hubtest.RoleCatalog()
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
		wantSkipped []members.Skip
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
			wantSkipped: []members.Skip{{Member: "sam", Reason: "provider_limit"}},
		},
		{
			name:        "retry window in memory is skipped",
			remembered:  true,
			candidates:  []slots.Candidate{lin, sam},
			want:        []slots.Candidate{sam},
			wantSkipped: []members.Skip{{Member: "lin", Reason: "retry_window"}},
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
			wantSkipped: []members.Skip{{Member: "zed", Reason: "provider_limit"}},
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
			db := &hubtest.QuotaStore{Store: hubtest.OpenStore(t), Rows: tt.quotas, Err: tt.storeErr}
			run := &members.Run{Assigner: hub.New(hub.Deps{Store: db, Now: func() time.Time { return now }}).Assigner, Cfg: cfg}
			if tt.remembered {
				run.Assigner.Monitor.MarkQuota("fake", "", errors.New("rate limited"))
			}
			got, skipped := run.SkipExhausted(t.Context(), tt.candidates)
			if !slices.Equal(got, tt.want) || !slices.Equal(skipped, tt.wantSkipped) {
				t.Fatalf("candidates = %+v, skipped = %+v, want %+v, %+v", got, skipped, tt.want, tt.wantSkipped)
			}
		})
	}
}

func TestRoleAssignmentRecordsSkippedMembers(t *testing.T) {
	const reviewStep = 2 // the review step of route, as recorded in member_assigned
	const crossProvider = `,"cross_provider":true`
	if !strings.Contains(hubtest.TeamConfig, crossProvider) {
		t.Fatal("teamConfig no longer sets cross_provider on the review step")
	}
	reviewers := strings.Replace(hubtest.TeamConfig, crossProvider, "", 1)
	tests := []struct {
		name       string
		exhausted  []string
		wantMember string
		wantSkips  []members.Skip
	}{
		{
			name:       "exhausted member is skipped",
			exhausted:  []string{"fake"},
			wantMember: "sam",
			wantSkips:  []members.Skip{{Member: "lin", Reason: "provider_limit"}},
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
			db := &hubtest.QuotaStore{Store: hubtest.OpenStore(t)}
			for _, provider := range tt.exhausted {
				db.Rows = append(db.Rows, storage.ProviderQuota{Provider: provider, ExhaustedAt: now, RenewsAt: now.Add(time.Hour), Reason: "provider_limit"})
			}
			h := hubtest.TeamHub(t, db, t.TempDir(), hubtest.NewMemberAgents(false))
			hubtest.StartHub(t, h)
			if _, err := h.Publish(t.Context(), []byte(reviewers), "none", true); err != nil {
				t.Fatal(err)
			}
			task := hubtest.SubmitRoute(t, h)
			hubtest.WaitForApprovals(t, db, 1)
			got := hubtest.Assignments(t, db, task.ID)[reviewStep]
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
	db := hubtest.OpenStore(t)
	agentsFor := hubtest.NewMemberAgents(false)
	h := hubtest.TeamHub(t, db, t.TempDir(), agentsFor)
	inner := h.Runner.NewAgent
	h.Runner.NewAgent = func(name string, options agents.Options) (agents.Agent, error) {
		agent, err := inner(name, options)
		if err != nil || name == checks.Adapter {
			return agent, err
		}
		return hubtest.FuncAgent(func(ctx context.Context, step agents.Step, emit func(agents.Event)) (agents.Result, error) {
			if step.Model == "lin" {
				return agents.Result{}, &agents.QuotaError{ResumeAt: time.Now().Add(135 * time.Hour)}
			}
			return agent.Run(ctx, step, emit)
		}), nil
	}
	hubtest.StartHub(t, h)
	reviewers := strings.Replace(hubtest.TeamConfig, `,"cross_provider":true`, "", 1)
	// Sam joins the team after the first task, so sam never takes over from lin.
	alone := strings.Replace(reviewers, `"sam":{"profile":"rev-b","role":"reviewer"`, `"sam":{"profile":"rev-b","role":"later"`, 1)
	if alone == reviewers {
		t.Fatal("sam is not in the team")
	}
	revision, err := h.Publish(t.Context(), []byte(alone), "none", true)
	if err != nil {
		t.Fatal(err)
	}
	first := hubtest.SubmitRoute(t, h)
	hubtest.WaitForStatus(t, db, first.ID, tasks.Paused)
	if _, err := h.Publish(t.Context(), []byte(reviewers), revision.ID, true); err != nil {
		t.Fatal(err)
	}
	second := hubtest.SubmitRoute(t, h)
	hubtest.WaitForApprovals(t, db, 1)
	want := []members.Skip{{Member: "lin", Reason: "provider_limit"}}
	got := hubtest.Assignments(t, db, second.ID)[reviewStep]
	if len(got) != 1 || got[0].Member != "sam" || !slices.Equal(got[0].Skipped, want) {
		t.Fatalf("review assignments = %+v, want sam skipping %+v", got, want)
	}

	restarted := &members.Run{Assigner: hub.New(hub.Deps{Store: db}).Assigner, Cfg: workflows.Catalog{
		Profiles: map[string]workflows.Profile{"rev-a": {Adapter: "fake", Model: "lin"}, "rev-b": {Adapter: "fake-b", Model: "sam"}},
		Team:     map[string]workflows.TeamMember{"lin": {Profile: "rev-a"}, "sam": {Profile: "rev-b"}},
	}}
	open, skipped := restarted.SkipExhausted(t.Context(), []slots.Candidate{{Name: "lin"}, {Name: "sam"}})
	if !slices.Equal(open, []slots.Candidate{{Name: "sam"}}) || !slices.Equal(skipped, want) {
		t.Fatalf("after restart candidates = %+v, skipped = %+v", open, skipped)
	}
}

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

func TestRoleStepsRunFiveTasksWithinMemberLimitsAndCrossProvider(t *testing.T) {
	db := hubtest.OpenStore(t)
	agentsFor := hubtest.NewMemberAgents(false)
	h := hubtest.TeamHub(t, db, t.TempDir(), agentsFor)
	hubtest.StartHub(t, h)
	if _, err := h.Publish(t.Context(), []byte(hubtest.TeamConfig), "none", true); err != nil {
		t.Fatal(err)
	}
	var submitted []tasks.Task
	for range 5 {
		submitted = append(submitted, hubtest.SubmitRoute(t, h))
	}
	approvals := hubtest.WaitForApprovals(t, db, 5)
	agentsFor.Mu.Lock()
	peak := maps.Clone(agentsFor.Peak)
	agentsFor.Mu.Unlock()
	limits := map[string]int{"ada": 1, "bob": 1, "lin": 1, "sam": 2}
	for member, n := range peak {
		if n > limits[member] {
			t.Errorf("member %s ran %d steps at once, limit %d", member, n, limits[member])
		}
	}
	adapters := map[string]string{"ada": "fake", "bob": "fake-b", "lin": "fake", "sam": "fake-b"}
	for _, task := range submitted {
		got := hubtest.Assignments(t, db, task.ID)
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
		hubtest.WaitForStatus(t, db, task.ID, tasks.Succeeded)
	}
	if load := h.MemberLoad(); len(load) != 0 {
		t.Fatalf("member load after the run = %+v", load)
	}
}

func TestMemberQueueServesWaitingTasksBySeqAndCancelRemovesAWaiter(t *testing.T) {
	db := hubtest.OpenStore(t)
	agentsFor := hubtest.NewMemberAgents(true)
	h := hubtest.TeamHub(t, db, t.TempDir(), agentsFor)
	hubtest.StartHub(t, h)
	if _, err := h.Publish(t.Context(), []byte(queueConfig), "none", true); err != nil {
		t.Fatal(err)
	}
	first := hubtest.SubmitRoute(t, h)
	if call := hubtest.ReceiveCall(t, agentsFor); call.Task != first.ID || call.Member != "ada" {
		t.Fatalf("first call = %+v", call)
	}
	second, third, fourth := hubtest.SubmitRoute(t, h), hubtest.SubmitRoute(t, h), hubtest.SubmitRoute(t, h)
	hubtest.WaitForMemberQueue(t, h, []string{second.ID, third.ID, fourth.ID})
	if load := h.MemberLoad()["ada"]; !slices.Equal(load.Running, []string{first.ID}) {
		t.Fatalf("running = %v", load.Running)
	}
	waiting, err := db.Get(t.Context(), second.ID)
	if err != nil || waiting.Status != tasks.Running || waiting.Step != 0 {
		t.Fatalf("waiting task = %+v, %v", waiting, err)
	}
	// The waiter joins the queue before its member_queued event is written.
	queued := hubtest.WaitForEvents(t, db, second.ID, tasks.MemberQueued, 1)
	if len(queued) != 1 || string(queued[0].Data) != `{"role":"implementer","position":1}` {
		t.Fatalf("member_queued = %+v", queued)
	}
	if err := h.Cancel(t.Context(), third.ID); err != nil {
		t.Fatal(err)
	}
	hubtest.WaitForStatus(t, db, third.ID, tasks.Cancelled)
	hubtest.WaitForMemberQueue(t, h, []string{second.ID, fourth.ID})
	order := []string{first.ID}
	for range 3 {
		agentsFor.Release <- struct{}{}
		if len(order) < 3 {
			order = append(order, hubtest.ReceiveCall(t, agentsFor).Task)
		}
	}
	if want := []string{first.ID, second.ID, fourth.ID}; !slices.Equal(order, want) {
		t.Fatalf("service order = %v, want %v", order, want)
	}
	hubtest.WaitForApprovals(t, db, 3)
	if got := hubtest.Assignments(t, db, third.ID); len(got) != 0 {
		t.Fatalf("cancelled waiter was assigned: %+v", got)
	}
}

func TestRevisionRerunsOnTheSameMemberAndSession(t *testing.T) {
	db := hubtest.OpenStore(t)
	agentsFor := hubtest.NewMemberAgents(true)
	h := hubtest.TeamHub(t, db, t.TempDir(), agentsFor)
	hubtest.StartHub(t, h)
	// Exercise the default revision of the last agent before the gate.
	config := strings.Replace(hubtest.TeamConfig, `{"id":"review","type":"agent","role":"reviewer","cross_provider":true},`, "", 1)
	config = strings.Replace(config, `"of":["implement","review"],"revise":"implement"`, `"of":["implement"]`, 1)
	if _, err := h.Publish(t.Context(), []byte(config), "none", true); err != nil {
		t.Fatal(err)
	}
	first := hubtest.SubmitRoute(t, h)
	if call := hubtest.ReceiveCall(t, agentsFor); call.Member != "ada" {
		t.Fatalf("first implementer = %+v", call)
	}
	second := hubtest.SubmitRoute(t, h)
	if call := hubtest.ReceiveCall(t, agentsFor); call.Task != second.ID || call.Member != "bob" {
		t.Fatalf("second implementer = %+v, want bob while ada is busy", call)
	}
	agentsFor.Holding.Store(false)
	agentsFor.Release <- struct{}{}
	agentsFor.Release <- struct{}{}
	hubtest.WaitForApprovals(t, db, 2)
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
		deadline := time.Now().Add(hubtest.Wait)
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
	got := hubtest.Assignments(t, db, second.ID)
	if len(got[0]) != 2 || got[0][0].Member != "bob" || got[0][1].Member != "bob" {
		t.Fatalf("assignments = %+v", got)
	}
	var rerun *hubtest.MemberCall
	for _, call := range agentsFor.All() {
		if call.Task == second.ID && strings.Contains(call.Step.Prompt, "rename it") {
			rerun = &call
		}
	}
	if rerun == nil || rerun.Member != "bob" || rerun.Step.Session != "sess-bob" {
		t.Fatalf("revision call = %+v", rerun)
	}
	if got := hubtest.Assignments(t, db, first.ID); len(got[0]) != 1 || got[0][0].Member != "ada" {
		t.Fatalf("first task assignments = %+v", got)
	}
}

func TestRevisionKeepsTheReviewerAndItsCrossProviderPeer(t *testing.T) {
	db := hubtest.OpenStore(t)
	agentsFor := hubtest.NewMemberAgents(false)
	h := hubtest.TeamHub(t, db, t.TempDir(), agentsFor)
	hubtest.StartHub(t, h)
	if _, err := h.Publish(t.Context(), []byte(hubtest.TeamConfig), "none", true); err != nil {
		t.Fatal(err)
	}
	task := hubtest.SubmitRoute(t, h)
	gate := hubtest.WaitForApprovals(t, db, 1)[0]
	if _, err := h.RequestChanges(t.Context(), gate.ID, gate.Hash, "again"); err != nil {
		t.Fatal(err)
	}
	hubtest.NextApproval(t, db, gate.ID)
	got := hubtest.Assignments(t, db, task.ID)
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
	h := hubtest.TeamHub(t, db, dir, hubtest.NewMemberAgents(false))
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- h.Run(ctx) }()
	<-h.Ready()
	if _, err := h.Publish(t.Context(), []byte(queueConfig), "none", true); err != nil {
		t.Fatal(err)
	}
	var submitted []tasks.Task
	for range 3 {
		submitted = append(submitted, hubtest.SubmitRoute(t, h))
	}
	gates := hubtest.WaitForApprovals(t, db, 3)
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
	agentsFor := hubtest.NewMemberAgents(true)
	h = hubtest.TeamHub(t, db, dir, agentsFor)
	hubtest.StartHub(t, h)
	running := hubtest.ReceiveCall(t, agentsFor).Task
	var rest []string
	for _, task := range submitted {
		if task.ID != running {
			rest = append(rest, task.ID)
		}
	}
	hubtest.WaitForMemberQueue(t, h, rest)
	order := []string{running}
	for range 3 {
		agentsFor.Release <- struct{}{}
		if len(order) < 3 {
			order = append(order, hubtest.ReceiveCall(t, agentsFor).Task)
		}
	}
	if want := append([]string{running}, rest...); !slices.Equal(order, want) {
		t.Fatalf("service order after restart = %v, want %v", order, want)
	}
	hubtest.WaitForApprovals(t, db, 3)
}

func TestCheckRepairRunsOnTheHeldMember(t *testing.T) {
	db := hubtest.OpenStore(t)
	agentsFor := hubtest.NewMemberAgents(false)
	agentsFor.FailChecks.Store(1)
	h := hubtest.TeamHub(t, db, t.TempDir(), agentsFor)
	hubtest.StartHub(t, h)
	config := strings.Replace(hubtest.TeamConfig, `"check":true`, `"check":true,"max_fix_attempts":1`, 1)
	if _, err := h.Publish(t.Context(), []byte(config), "none", true); err != nil {
		t.Fatal(err)
	}
	task := hubtest.SubmitRoute(t, h)
	hubtest.WaitForApprovals(t, db, 1)
	var names []string
	for _, call := range agentsFor.All() {
		names = append(names, call.Member)
	}
	if want := []string{"ada", "ada", "sam"}; !slices.Equal(names, want) {
		t.Fatalf("agent runs = %v, want %v", names, want)
	}
	if got := hubtest.Assignments(t, db, task.ID); len(got[0]) != 1 || got[0][0].Member != "ada" || len(got[2]) != 1 {
		t.Fatalf("assignments = %+v, want one per step", got)
	}
}
