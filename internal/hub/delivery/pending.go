package delivery

import (
	"cmp"
	"context"
	"fmt"
	"os"
	"slices"
	"sync"

	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

// pendingDeliveries holds the project roots whose succeeded tasks still have an
// automatic delivery ahead, so the next workspace of a root starts from the
// branch tip that delivery leaves. The zero value is ready to use.
type pendingDeliveries struct {
	mu    sync.Mutex
	roots map[string]*pendingRoot
	// roots of the tasks that hold one, by task.
	tasks map[string]string
}

// begin marks the delivery of task, a task of the project at root, as pending.
func (p *pendingDeliveries) begin(id, root string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if _, ok := p.tasks[id]; ok {
		return
	}
	if p.tasks == nil {
		p.tasks, p.roots = make(map[string]string), make(map[string]*pendingRoot)
	}
	if p.roots[root] == nil {
		p.roots[root] = &pendingRoot{done: make(chan struct{})}
	}
	p.tasks[id] = root
	p.roots[root].open++
}

// end marks the delivery of a task as ended, delivered, failed or never started.
func (p *pendingDeliveries) end(id string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	root, ok := p.tasks[id]
	if !ok {
		return
	}
	delete(p.tasks, id)
	p.roots[root].open--
	if p.roots[root].open == 0 {
		close(p.roots[root].done)
		delete(p.roots, root)
	}
}

// wait blocks until no automatic delivery of the root is pending. Cancelling
// ctx stops the wait.
func (p *pendingDeliveries) wait(ctx context.Context, root string) error {
	for {
		p.mu.Lock()
		pending := p.roots[root]
		p.mu.Unlock()
		if pending == nil {
			return nil
		}
		select {
		case <-pending.done:
		case <-ctx.Done():
			return context.Cause(ctx)
		}
	}
}

// HoldDelivery marks the automatic delivery of a task that is about to succeed
// as pending, before the task frees its slot. AutoDeliver ends the mark. It
// returns work with the target of that delivery, which the store records with
// the success: a daemon that dies before the delivery starts finds it again.
func (h *Deliverer) HoldDelivery(task tasks.Task, root string, work tasks.Delivery) tasks.Delivery {
	if tasks.IsParallelWorkflow(task.Workflow) {
		return work
	}
	ctx := context.Background()
	if resolution, err := h.Resolution(ctx, task); err != nil || resolution != nil {
		return work
	}
	pinned, rails, err := h.Catalogs.TaskRails(ctx, task)
	if err != nil || rails.Git.Integrate == nil {
		return work
	}
	if flow, _ := pinned.FindWorkflow(task.Workflow); slices.ContainsFunc(flow.Steps, workflows.Step.TakesWork) {
		return work // The workflow says itself where its work goes.
	}
	h.pending.begin(task.ID, root)
	if work.Branch != "" && !h.Switch.AutonomyPaused(ctx) {
		work.Into = rails.Git.Integrate.Into[0]
		work.Method = cmp.Or(rails.Git.Integrate.Method, workflows.IntegrateMerge)
	}
	return work
}

// ReleaseDelivery forgets the automatic delivery that HoldDelivery announced for
// a task whose end was not stored.
func (h *Deliverer) ReleaseDelivery(id string) { h.pending.end(id) }

// WaitForDelivery holds the creation of a task's workspace until the automatic
// deliveries of its project root ended, so it starts from the branch they
// moved. It waits before any lock or slot is taken, which the deliveries need.
// An existing workspace is resumed without waiting.
func (h *Deliverer) WaitForDelivery(ctx context.Context, workspace, root string) error {
	if _, err := os.Stat(workspace); err == nil {
		return nil
	}
	if err := h.pending.wait(ctx, root); err != nil {
		return fmt.Errorf("wait for the automatic delivery of the previous task: %w", err)
	}
	return nil
}
