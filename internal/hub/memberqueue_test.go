package hub

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/internal/workflows"
)

type grant struct {
	task   string
	member string
	err    error
}

func acquireAsync(q *memberQueue, ctx context.Context, seq int64, candidates ...memberCandidate) <-chan grant {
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
	deadline := time.Now().Add(5 * time.Second)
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
	case <-time.After(5 * time.Second):
		t.Fatal("no member granted")
		return grant{}
	}
}

func TestMemberQueueServesWaitersInSeqOrderWhateverTheJoinOrder(t *testing.T) {
	var q memberQueue
	ada := memberCandidate{name: "ada", limit: 1}
	first := receiveGrant(t, acquireAsync(&q, t.Context(), 1, ada))
	if first.member != "ada" || first.err != nil {
		t.Fatalf("first = %+v", first)
	}
	// Tasks rejoining after a restart can arrive in any order.
	third := acquireAsync(&q, t.Context(), 3, ada)
	waitQueued(t, &q, "ada", []string{"t_0003"})
	second := acquireAsync(&q, t.Context(), 2, ada)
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
	receiveGrant(t, acquireAsync(&q, t.Context(), 1, ada))
	ctx, cancel := context.WithCancel(t.Context())
	cancelled := acquireAsync(&q, ctx, 2, ada)
	next := acquireAsync(&q, t.Context(), 3, ada)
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
		g := receiveGrant(t, acquireAsync(&q, t.Context(), seq, pool...))
		got = append(got, g.member)
	}
	if !slices.Equal(got, []string{"ada", "bob", "ada"}) {
		t.Fatalf("grants = %v, want lowest load then name", got)
	}
	fourth := acquireAsync(&q, t.Context(), 4, pool...)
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
