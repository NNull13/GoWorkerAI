package hub

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	gitws "github.com/NNull13/GoWorkerAI/v2/internal/workspaces/git"
)

func TestPendingDeliveriesWait(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name      string
		begins    map[string]string // task to root
		ends      []string
		root      string
		cancelled bool
		wantErr   error
	}{
		{name: "another root does not wait", begins: map[string]string{"t1": "a"}, root: "b", cancelled: true},
		{name: "a root without deliveries", root: "a", cancelled: true},
		{name: "every delivery ended", begins: map[string]string{"t1": "a", "t2": "a"}, ends: []string{"t1", "t2"}, root: "a", cancelled: true},
		{name: "a delivery is still open", begins: map[string]string{"t1": "a", "t2": "a"}, ends: []string{"t1"}, root: "a", cancelled: true, wantErr: context.Canceled},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var p pendingDeliveries
			for id, root := range tt.begins {
				p.begin(id, root)
			}
			for _, id := range tt.ends {
				p.end(id)
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if tt.cancelled {
				cancel()
			}
			if err := p.wait(ctx, tt.root); !errors.Is(err, tt.wantErr) {
				t.Errorf("wait = %v, want %v", err, tt.wantErr)
			}
		})
	}
}

// ensureRecorder keeps the tip of develop each time a workspace is created.
type ensureRecorder struct {
	*gitws.Workspace
	tips chan string
}

func (r *ensureRecorder) Ensure(ctx context.Context, project, path, branch, commit string) (string, error) {
	tip, err := r.BranchTip(ctx, project, "develop")
	if err != nil {
		return "", err
	}
	r.tips <- tip
	return r.Workspace.Ensure(ctx, project, path, branch, commit)
}

// holdDelivery makes the check of a delivery wait until release is called or
// the hub stops, then exit with status. entered receives once it waits.
func (f *deliverFixture) holdDelivery(status int) (entered <-chan struct{}, release func()) {
	in, gate := make(chan struct{}, 1), make(chan struct{})
	f.check = func(string) int {
		in <- struct{}{}
		select {
		case <-gate:
		case <-f.stopping.Done():
		}
		return status
	}
	return in, sync.OnceFunc(func() { close(gate) })
}

// queueBehindDelivery succeeds a first task, waits until its automatic delivery
// holds, and queues a second task of the project, which the hub starts.
func queueBehindDelivery(t *testing.T, f *deliverFixture, entered <-chan struct{}) tasks.Task {
	t.Helper()
	f.succeed(t)
	receiveParallel(t, entered)
	second, _, err := f.Submit(t.Context(), storage.Request{Workflow: "demo", Project: "repo"})
	if err != nil {
		t.Fatal(err)
	}
	return waitForStatus(t, f.db, second.ID, tasks.Running)
}

func TestNextWorkspaceWaitsForTheAutomaticDelivery(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name      string
		check     int
		wantMoved bool
	}{
		{name: "delivered", wantMoved: true},
		{name: "failed", check: 1},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := newDeliverFixture(t, "", `"git":{"integrate":{"into":["develop"]}}`)
			recorder := &ensureRecorder{Workspace: gitws.New(), tips: make(chan string, 4)}
			f.ws = recorder
			entered, release := f.holdDelivery(tt.check)
			defer release()
			startHub(t, f.Hub)
			before, err := recorder.BranchTip(t.Context(), f.root, "develop")
			if err != nil {
				t.Fatal(err)
			}
			second := queueBehindDelivery(t, f, entered)
			release()
			waitForStatus(t, f.db, second.ID, tasks.Succeeded)
			receiveParallel(t, recorder.tips) // the first task's workspace
			got := receiveParallel(t, recorder.tips)
			after, err := recorder.BranchTip(t.Context(), f.root, "develop")
			if err != nil {
				t.Fatal(err)
			}
			if got != after || (after != before) != tt.wantMoved {
				t.Errorf("second workspace started at %s, develop was %s and is %s; want it started at the final tip, moved = %v", got, before, after, tt.wantMoved)
			}
		})
	}
}

func TestCancellingATaskWaitingForADelivery(t *testing.T) {
	t.Parallel()
	f := newDeliverFixture(t, "", `"git":{"integrate":{"into":["develop"]}}`)
	entered, release := f.holdDelivery(0)
	defer release()
	startHub(t, f.Hub)
	second := queueBehindDelivery(t, f, entered)
	if err := f.Cancel(t.Context(), second.ID); err != nil {
		t.Fatal(err)
	}
	waitForStatus(t, f.db, second.ID, tasks.Cancelled)
}

func TestStoppingTheHubWhileATaskWaitsForADelivery(t *testing.T) {
	t.Parallel()
	f := newDeliverFixture(t, "", `"git":{"integrate":{"into":["develop"]}}`)
	entered, release := f.holdDelivery(0)
	defer release()
	ctx, stop := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- f.Run(ctx) }()
	<-f.Ready()
	queueBehindDelivery(t, f, entered)
	stop()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}
