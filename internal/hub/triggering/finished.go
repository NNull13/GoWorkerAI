package triggering

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/NNull13/GoWorkerAI/v2/client"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/evidence"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	"github.com/NNull13/GoWorkerAI/v2/internal/triggers"
	"github.com/NNull13/GoWorkerAI/v2/internal/triggers/finished"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

// finishedLog reads the tasks whose end starts a trigger.
type finishedLog struct {
	h       *Poller
	id      string
	trigger workflows.Trigger
}

func (l *finishedLog) filter() storage.FinishedFilter {
	statuses := map[string][]tasks.Status{
		finished.Succeeded: {tasks.Succeeded},
		finished.Failed:    {tasks.Failed, tasks.TaskRejected},
		finished.Any:       {tasks.Succeeded, tasks.Failed, tasks.TaskRejected},
	}
	return storage.FinishedFilter{Workflow: l.trigger.After, Project: l.trigger.Project, Statuses: statuses[l.trigger.Outcome]}
}

// Next returns the next task that ended. One whose work is on its way into a
// branch waits: what it starts may need that branch.
func (l *finishedLog) Next(ctx context.Context, cursor string) (*finished.Task, string, error) {
	next, end, err := l.h.Store.NextFinished(ctx, l.filter(), cursor)
	if err != nil || next.Task.ID == "" {
		return nil, end, err
	}
	delivery, err := l.h.Deliverer.LastDelivery(ctx, next.Task.ID)
	if err != nil || delivery != nil && delivery.State == client.IntegrationRunning {
		return nil, "", err
	}
	task, err := l.read(ctx, next)
	return &task, "", err
}

func (l *finishedLog) Task(ctx context.Context, id string) (finished.Task, error) {
	task, err := l.h.Store.Get(ctx, id)
	if err != nil {
		return finished.Task{}, err
	}
	if tasks.IsParallelWorkflow(task.Workflow) {
		return finished.Task{}, storage.ErrNotFound
	}
	return l.read(ctx, storage.FinishedTask{Task: task})
}

// recent returns an item per task that ended, newest first.
func (l *finishedLog) recent(ctx context.Context) ([]triggers.Item, error) {
	last, err := l.h.Store.RecentFinished(ctx, l.filter(), triggers.MaxRecent)
	if err != nil {
		return nil, err
	}
	items := make([]triggers.Item, len(last))
	for i, ended := range last {
		task, err := l.read(ctx, ended)
		if err != nil {
			return nil, err
		}
		items[i] = l.trigger.Finished.Item(task)
	}
	return items, nil
}

func (l *finishedLog) read(ctx context.Context, ended storage.FinishedTask) (finished.Task, error) {
	task := ended.Task
	result := finished.Task{ID: task.ID, Workflow: task.Workflow, Status: string(task.Status), Reason: task.Reason, At: ended.At}
	dec := json.NewDecoder(bytes.NewReader(task.Inputs))
	dec.UseNumber()
	if err := dec.Decode(&result.Inputs); err != nil {
		return result, fmt.Errorf("read the inputs of %s: %w", task.ID, err)
	}
	result.Title = cmp.Or(titleOf(result.Inputs), task.Workflow)
	if task.Delivery != nil {
		result.Branch, result.Commit = task.Delivery.Branch, task.Delivery.Commit
	}
	delivery, err := l.h.Deliverer.LastDelivery(ctx, task.ID)
	if err != nil {
		return result, err
	}
	if delivery != nil && delivery.State == client.IntegrationDelivered {
		// Its own branch is gone.
		result.Branch, result.Commit = delivery.Into, delivery.Commit
	}
	if task.Status == tasks.Succeeded {
		result.Reason = ""
	}
	if result.Result, err = l.h.lastAnswer(ctx, task); err != nil {
		return result, err
	}
	result.OwnChain, err = l.h.Store.LedTo(ctx, l.id, task.ID)
	return result, err
}

// lastAnswer returns what the last agent step of a task answered.
func (h *Poller) lastAnswer(ctx context.Context, task tasks.Task) (string, error) {
	revision, err := h.Store.Revision(ctx, task.Revision)
	if err != nil {
		return "", err
	}
	catalog, err := h.Catalogs.Catalog(revision)
	if err != nil {
		return "", err
	}
	flow, _ := catalog.FindWorkflow(task.Workflow)
	return (evidence.History{Store: h.Store}).LastAnswer(ctx, task, flow, false)
}

// titleOf names a task as the window does: its summary or the first line of
// what it was asked.
func titleOf(inputs map[string]any) string {
	for _, name := range append([]string{"summary", "brief", "issue", "title", "goal", "prompt", "request"}, slices.Sorted(maps.Keys(inputs))...) {
		text, _ := inputs[name].(string)
		if line, _, _ := strings.Cut(strings.TrimSpace(text), "\n"); line != "" {
			return strings.TrimSpace(line)
		}
	}
	return ""
}
