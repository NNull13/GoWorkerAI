package slots

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"
)

const wait = 30 * time.Second

type grant struct {
	task   string
	member string
	err    error
}

func acquireAsync(ctx context.Context, q *Members, seq int64, candidates ...Candidate) <-chan grant {
	out := make(chan grant, 1)
	task := fmt.Sprintf("t_%04d", seq)
	go func() {
		member, err := q.Acquire(ctx, seq, task, "implementer", candidates, nil)
		out <- grant{task, member, err}
	}()
	return out
}

func waitQueued(t *testing.T, q *Members, member string, want []string) {
	t.Helper()
	deadline := time.Now().Add(wait)
	for {
		if got := q.Load()[member].Queued; slices.Equal(got, want) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("queued on %s = %v, want %v", member, q.Load()[member].Queued, want)
		}
		time.Sleep(time.Millisecond)
	}
}

func receiveGrant(t *testing.T, ch <-chan grant) grant {
	t.Helper()
	select {
	case g := <-ch:
		return g
	case <-time.After(wait):
		t.Fatal("no member granted")
		return grant{}
	}
}

func TestMembersServesWaitersInSeqOrderWhateverTheJoinOrder(t *testing.T) {
	var q Members
	ada := Candidate{Name: "ada", Limit: 1}
	first := receiveGrant(t, acquireAsync(t.Context(), &q, 1, ada))
	if first.member != "ada" || first.err != nil {
		t.Fatalf("first = %+v", first)
	}
	// Tasks rejoining after a restart can arrive in any order.
	third := acquireAsync(t.Context(), &q, 3, ada)
	waitQueued(t, &q, "ada", []string{"t_0003"})
	second := acquireAsync(t.Context(), &q, 2, ada)
	waitQueued(t, &q, "ada", []string{"t_0002", "t_0003"})
	if load := q.Load()["ada"]; !slices.Equal(load.Running, []string{"t_0001"}) {
		t.Fatalf("running = %v", load.Running)
	}
	q.Release("ada", "t_0001")
	if g := receiveGrant(t, second); g.member != "ada" {
		t.Fatalf("second = %+v", g)
	}
	select {
	case g := <-third:
		t.Fatalf("third served while the member is busy: %+v", g)
	default:
	}
	q.Release("ada", "t_0002")
	if g := receiveGrant(t, third); g.member != "ada" {
		t.Fatalf("third = %+v", g)
	}
	q.Release("ada", "t_0003")
	if load := q.Load(); len(load) != 0 {
		t.Fatalf("load after release = %+v", load)
	}
}

func TestMembersReportsPositionWithinTheRole(t *testing.T) {
	var q Members
	ada := []Candidate{{Name: "ada", Limit: 1}}
	if _, err := q.Acquire(t.Context(), 1, "t_0001", "implementer", ada, nil); err != nil {
		t.Fatal(err)
	}
	other := []Candidate{{Name: "lin", Limit: 1}}
	if _, err := q.Acquire(t.Context(), 2, "t_0002", "reviewer", other, nil); err != nil {
		t.Fatal(err)
	}
	positions := make(chan int, 2)
	go func() {
		_, _ = q.Acquire(t.Context(), 3, "t_0003", "reviewer", other, func(p int) error { positions <- p; return nil })
	}()
	if got := <-positions; got != 1 {
		t.Fatalf("reviewer position = %d, want 1", got)
	}
	go func() {
		_, _ = q.Acquire(t.Context(), 4, "t_0004", "implementer", ada, func(p int) error { positions <- p; return nil })
	}()
	if got := <-positions; got != 1 {
		t.Fatalf("implementer position = %d, want 1: other roles do not count", got)
	}
	q.Release("lin", "t_0002")
	q.Release("ada", "t_0001")
}

func TestMembersCancelRemovesTheWaiter(t *testing.T) {
	var q Members
	ada := Candidate{Name: "ada", Limit: 1}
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
	q.Release("ada", "t_0001")
	if g := receiveGrant(t, next); g.member != "ada" || g.err != nil {
		t.Fatalf("next = %+v", g)
	}
}

func TestMembersAbandonReturnsAConcurrentGrant(t *testing.T) {
	var q Members
	waiter := &request{seq: 1, task: "t_0001", candidates: []Candidate{{Name: "ada", Limit: 1}}, granted: make(chan string, 1)}
	q.waiters = []*request{waiter}
	q.dispatchLocked()
	q.abandon(waiter)
	if load := q.Load(); len(load) != 0 {
		t.Fatalf("load = %+v, want the abandoned grant released", load)
	}
}

func TestMembersQueuedErrorAbandonsTheWait(t *testing.T) {
	var q Members
	ada := []Candidate{{Name: "ada", Limit: 1}}
	if _, err := q.Acquire(t.Context(), 1, "t_0001", "implementer", ada, nil); err != nil {
		t.Fatal(err)
	}
	boom := errors.New("store down")
	if _, err := q.Acquire(t.Context(), 2, "t_0002", "implementer", ada, func(int) error { return boom }); !errors.Is(err, boom) {
		t.Fatalf("err = %v", err)
	}
	if queued := q.Load()["ada"].Queued; len(queued) != 0 {
		t.Fatalf("queued = %v", queued)
	}
	if _, err := q.Acquire(t.Context(), 3, "t_0003", "implementer", nil, nil); err == nil {
		t.Fatal("acquire without candidates succeeded")
	}
}

func TestMembersHonorsLimitsAndPrefersTheLowestLoad(t *testing.T) {
	var q Members
	pool := []Candidate{{Name: "bob", Limit: 1}, {Name: "ada", Limit: 2}}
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
	q.Release("bob", "t_0002")
	if g := receiveGrant(t, fourth); g.member != "bob" {
		t.Fatalf("fourth = %+v", g)
	}
}

func TestMembersFollowsTheLimitsOfEachWaiter(t *testing.T) {
	const role = "implementer"
	old := Candidate{Name: "ada", Limit: 2}
	lowered := Candidate{Name: "ada", Limit: 1}
	for _, tt := range []struct {
		name string
		// held lists the tasks that hold a place on ada before the waiter joins.
		held       []string
		candidates []Candidate
		// releases are the tasks that free their place before the waiter is served.
		releases   []string
		wantMember string
	}{
		{"a lowered limit waits until the load is under it", []string{"t_0001", "t_0002"}, []Candidate{lowered}, []string{"t_0001", "t_0002"}, "ada"},
		{"the old limit still admits a second task", []string{"t_0001"}, []Candidate{old}, nil, "ada"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var q Members
			for i, task := range tt.held {
				if _, err := q.Acquire(t.Context(), int64(i+1), task, role, []Candidate{old}, nil); err != nil {
					t.Fatal(err)
				}
			}
			waiting := make(chan int, 1)
			granted := make(chan grant, 1)
			go func() {
				member, err := q.Acquire(t.Context(), 9, "t_0009", role, tt.candidates, func(position int) error {
					waiting <- position
					return nil
				})
				granted <- grant{"t_0009", member, err}
			}()
			if len(tt.releases) > 0 {
				<-waiting
				for _, task := range tt.releases[:len(tt.releases)-1] {
					q.Release("ada", task)
					if !slices.Contains(q.Load()["ada"].Queued, "t_0009") {
						t.Fatalf("waiter served after %s left, with the load still at the limit", task)
					}
				}
				q.Release("ada", tt.releases[len(tt.releases)-1])
			}
			if got := receiveGrant(t, granted); got.err != nil || got.member != tt.wantMember {
				t.Fatalf("grant = %+v, want %s", got, tt.wantMember)
			}
		})
	}
}
