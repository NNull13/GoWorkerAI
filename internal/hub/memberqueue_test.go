package hub

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/agents"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

type grant struct {
	task   string
	member string
	err    error
}

func acquireAsync(ctx context.Context, q *memberQueue, seq int64, candidates ...memberCandidate) <-chan grant {
	out := make(chan grant, 1)
	task := fmt.Sprintf("t_%04d", seq)
	go func() {
		member, err := q.acquire(ctx, seq, task, "implementer", candidates, nil)
		out <- grant{task, member, err}
	}()
	return out
}

func waitQueued(t *testing.T, q *memberQueue, member string, want []string) {
	t.Helper()
	deadline := time.Now().Add(testWait)
	for {
		if got := q.snapshot()[member].Queued; slices.Equal(got, want) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("queued on %s = %v, want %v", member, q.snapshot()[member].Queued, want)
		}
		time.Sleep(time.Millisecond)
	}
}

func receiveGrant(t *testing.T, ch <-chan grant) grant {
	t.Helper()
	select {
	case g := <-ch:
		return g
	case <-time.After(testWait):
		t.Fatal("no member granted")
		return grant{}
	}
}

func TestMemberQueueServesWaitersInSeqOrderWhateverTheJoinOrder(t *testing.T) {
	var q memberQueue
	ada := memberCandidate{name: "ada", limit: 1}
	first := receiveGrant(t, acquireAsync(t.Context(), &q, 1, ada))
	if first.member != "ada" || first.err != nil {
		t.Fatalf("first = %+v", first)
	}
	// Tasks rejoining after a restart can arrive in any order.
	third := acquireAsync(t.Context(), &q, 3, ada)
	waitQueued(t, &q, "ada", []string{"t_0003"})
	second := acquireAsync(t.Context(), &q, 2, ada)
	waitQueued(t, &q, "ada", []string{"t_0002", "t_0003"})
	if load := q.snapshot()["ada"]; !slices.Equal(load.Running, []string{"t_0001"}) {
		t.Fatalf("running = %v", load.Running)
	}
	q.release("ada", "t_0001")
	if g := receiveGrant(t, second); g.member != "ada" {
		t.Fatalf("second = %+v", g)
	}
	select {
	case g := <-third:
		t.Fatalf("third served while the member is busy: %+v", g)
	default:
	}
	q.release("ada", "t_0002")
	if g := receiveGrant(t, third); g.member != "ada" {
		t.Fatalf("third = %+v", g)
	}
	q.release("ada", "t_0003")
	if load := q.snapshot(); len(load) != 0 {
		t.Fatalf("load after release = %+v", load)
	}
}

func TestMemberQueueReportsPositionWithinTheRole(t *testing.T) {
	var q memberQueue
	ada := []memberCandidate{{name: "ada", limit: 1}}
	if _, err := q.acquire(t.Context(), 1, "t_0001", "implementer", ada, nil); err != nil {
		t.Fatal(err)
	}
	other := []memberCandidate{{name: "lin", limit: 1}}
	if _, err := q.acquire(t.Context(), 2, "t_0002", "reviewer", other, nil); err != nil {
		t.Fatal(err)
	}
	positions := make(chan int, 2)
	go func() {
		_, _ = q.acquire(t.Context(), 3, "t_0003", "reviewer", other, func(p int) error { positions <- p; return nil })
	}()
	if got := <-positions; got != 1 {
		t.Fatalf("reviewer position = %d, want 1", got)
	}
	go func() {
		_, _ = q.acquire(t.Context(), 4, "t_0004", "implementer", ada, func(p int) error { positions <- p; return nil })
	}()
	if got := <-positions; got != 1 {
		t.Fatalf("implementer position = %d, want 1: other roles do not count", got)
	}
	q.release("lin", "t_0002")
	q.release("ada", "t_0001")
}

func TestMemberQueueCancelRemovesTheWaiter(t *testing.T) {
	var q memberQueue
	ada := memberCandidate{name: "ada", limit: 1}
	receiveGrant(t, acquireAsync(t.Context(), &q, 1, ada))
	ctx, cancel := context.WithCancel(t.Context())
	cancelled := acquireAsync(ctx, &q, 2, ada)
	next := acquireAsync(t.Context(), &q, 3, ada)
	waitQueued(t, &q, "ada", []string{"t_0002", "t_0003"})
	cancel()
	if g := receiveGrant(t, cancelled); !errors.Is(g.err, context.Canceled) {
		t.Fatalf("cancelled waiter = %+v", g)
	}
	waitQueued(t, &q, "ada", []string{"t_0003"})
	q.release("ada", "t_0001")
	if g := receiveGrant(t, next); g.member != "ada" || g.err != nil {
		t.Fatalf("next = %+v", g)
	}
}

func TestMemberQueueAbandonReturnsAConcurrentGrant(t *testing.T) {
	var q memberQueue
	waiter := &memberWaiter{seq: 1, task: "t_0001", candidates: []memberCandidate{{name: "ada", limit: 1}}, granted: make(chan string, 1)}
	q.waiters = []*memberWaiter{waiter}
	q.dispatchLocked()
	q.abandon(waiter)
	if load := q.snapshot(); len(load) != 0 {
		t.Fatalf("load = %+v, want the abandoned grant released", load)
	}
}

func TestMemberQueueQueuedErrorAbandonsTheWait(t *testing.T) {
	var q memberQueue
	ada := []memberCandidate{{name: "ada", limit: 1}}
	if _, err := q.acquire(t.Context(), 1, "t_0001", "implementer", ada, nil); err != nil {
		t.Fatal(err)
	}
	boom := errors.New("store down")
	if _, err := q.acquire(t.Context(), 2, "t_0002", "implementer", ada, func(int) error { return boom }); !errors.Is(err, boom) {
		t.Fatalf("err = %v", err)
	}
	if queued := q.snapshot()["ada"].Queued; len(queued) != 0 {
		t.Fatalf("queued = %v", queued)
	}
	if _, err := q.acquire(t.Context(), 3, "t_0003", "implementer", nil, nil); err == nil {
		t.Fatal("acquire without candidates succeeded")
	}
}

func TestMemberQueueHonorsLimitsAndPrefersTheLowestLoad(t *testing.T) {
	var q memberQueue
	pool := []memberCandidate{{name: "bob", limit: 1}, {name: "ada", limit: 2}}
	var got []string
	for seq := int64(1); seq <= 3; seq++ {
		g := receiveGrant(t, acquireAsync(t.Context(), &q, seq, pool...))
		got = append(got, g.member)
	}
	if !slices.Equal(got, []string{"ada", "bob", "ada"}) {
		t.Fatalf("grants = %v, want lowest load then name", got)
	}
	fourth := acquireAsync(t.Context(), &q, 4, pool...)
	waitQueued(t, &q, "ada", []string{"t_0004"})
	waitQueued(t, &q, "bob", []string{"t_0004"})
	q.release("bob", "t_0002")
	if g := receiveGrant(t, fourth); g.member != "bob" {
		t.Fatalf("fourth = %+v", g)
	}
}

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
	names := func(candidates []memberCandidate) []string {
		var out []string
		for _, c := range candidates {
			out = append(out, c.name)
		}
		return out
	}
	run := &memberRun{cfg: roleCatalog(), workflow: workflow, assigned: map[int]string{}}
	all, err := run.candidates(workflow.Steps[0], 0)
	if err != nil || !slices.Equal(names(all), []string{"ada", "bob"}) || all[1].limit != 2 {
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
	lin, sam, zed := memberCandidate{name: "lin", limit: 1}, memberCandidate{name: "sam", limit: 1}, memberCandidate{name: "zed", limit: 1}
	limit := func(provider, model, reason string, renews time.Time) storage.ProviderQuota {
		return storage.ProviderQuota{Provider: provider, Model: model, ExhaustedAt: now, RenewsAt: renews, Reason: reason}
	}
	tests := []struct {
		name        string
		quotas      []storage.ProviderQuota
		remembered  bool
		storeErr    error
		candidates  []memberCandidate
		want        []memberCandidate
		wantSkipped []memberSkip
	}{
		{
			name:       "no quota pause",
			candidates: []memberCandidate{lin, sam},
			want:       []memberCandidate{lin, sam},
		},
		{
			name:        "exhausted provider is skipped",
			quotas:      []storage.ProviderQuota{limit("fake-b", "", "provider_limit", now.Add(135*time.Hour))},
			candidates:  []memberCandidate{lin, sam},
			want:        []memberCandidate{lin},
			wantSkipped: []memberSkip{{Member: "sam", Reason: "provider_limit"}},
		},
		{
			name:        "retry window in memory is skipped",
			remembered:  true,
			candidates:  []memberCandidate{lin, sam},
			want:        []memberCandidate{sam},
			wantSkipped: []memberSkip{{Member: "lin", Reason: "retry_window"}},
		},
		{
			name: "all exhausted keeps every candidate",
			quotas: []storage.ProviderQuota{
				limit("fake", "", "provider_limit", now.Add(time.Hour)),
				limit("fake-b", "", "provider_limit", now.Add(2*time.Hour)),
			},
			candidates: []memberCandidate{lin, sam},
			want:       []memberCandidate{lin, sam},
		},
		{
			name:       "single exhausted candidate is kept",
			quotas:     []storage.ProviderQuota{limit("fake-b", "", "provider_limit", now.Add(time.Hour))},
			candidates: []memberCandidate{sam},
			want:       []memberCandidate{sam},
		},
		{
			name:       "store error keeps every candidate",
			storeErr:   errors.New("store down"),
			candidates: []memberCandidate{lin, sam},
			want:       []memberCandidate{lin, sam},
		},
		{
			name:       "one exhausted model leaves the member eligible",
			quotas:     []storage.ProviderQuota{limit("fake-b", "m1", "provider_limit", now.Add(time.Hour))},
			candidates: []memberCandidate{lin, zed},
			want:       []memberCandidate{lin, zed},
		},
		{
			name: "every model exhausted skips the member",
			quotas: []storage.ProviderQuota{
				limit("fake-b", "m1", "provider_limit", now.Add(time.Hour)),
				limit("fake-b", "m2", "provider_limit", now.Add(time.Hour)),
			},
			candidates:  []memberCandidate{lin, zed},
			want:        []memberCandidate{lin},
			wantSkipped: []memberSkip{{Member: "zed", Reason: "provider_limit"}},
		},
		{
			name:       "resumed quota is eligible again",
			quotas:     []storage.ProviderQuota{limit("fake-b", "", "provider_limit", now.Add(-time.Minute))},
			candidates: []memberCandidate{lin, sam},
			want:       []memberCandidate{lin, sam},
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
	open, skipped := restarted.skipExhausted(t.Context(), []memberCandidate{{name: "lin"}, {name: "sam"}})
	if !slices.Equal(open, []memberCandidate{{name: "sam"}}) || !slices.Equal(skipped, want) {
		t.Fatalf("after restart candidates = %+v, skipped = %+v", open, skipped)
	}
}

func TestMemberQueueFollowsTheLimitsOfEachWaiter(t *testing.T) {
	const role = "implementer"
	old := memberCandidate{name: "ada", limit: 2}
	lowered := memberCandidate{name: "ada", limit: 1}
	for _, tt := range []struct {
		name string
		// held lists the tasks that hold a place on ada before the waiter joins.
		held       []string
		candidates []memberCandidate
		// releases are the tasks that free their place before the waiter is served.
		releases   []string
		wantMember string
	}{
		{"a lowered limit waits until the load is under it", []string{"t_0001", "t_0002"}, []memberCandidate{lowered}, []string{"t_0001", "t_0002"}, "ada"},
		{"the old limit still admits a second task", []string{"t_0001"}, []memberCandidate{old}, nil, "ada"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var q memberQueue
			for i, task := range tt.held {
				if _, err := q.acquire(t.Context(), int64(i+1), task, role, []memberCandidate{old}, nil); err != nil {
					t.Fatal(err)
				}
			}
			waiting := make(chan int, 1)
			granted := make(chan grant, 1)
			go func() {
				member, err := q.acquire(t.Context(), 9, "t_0009", role, tt.candidates, func(position int) error {
					waiting <- position
					return nil
				})
				granted <- grant{"t_0009", member, err}
			}()
			if len(tt.releases) > 0 {
				<-waiting
				for _, task := range tt.releases[:len(tt.releases)-1] {
					q.release("ada", task)
					if !slices.Contains(q.snapshot()["ada"].Queued, "t_0009") {
						t.Fatalf("waiter served after %s left, with the load still at the limit", task)
					}
				}
				q.release("ada", tt.releases[len(tt.releases)-1])
			}
			if got := receiveGrant(t, granted); got.err != nil || got.member != tt.wantMember {
				t.Fatalf("grant = %+v, want %s", got, tt.wantMember)
			}
		})
	}
}
