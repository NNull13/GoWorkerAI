package hub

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
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	"github.com/NNull13/GoWorkerAI/v2/internal/triggers"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

// finishedLog reads the tasks whose end starts a trigger.
type finishedLog struct {
	h       *Hub
	id      string
	trigger workflows.Trigger
}

func (l *finishedLog) filter() storage.FinishedFilter {
	statuses := map[string][]tasks.Status{
		triggers.OutcomeSucceeded: {tasks.Succeeded},
		triggers.OutcomeFailed:    {tasks.Failed, tasks.TaskRejected},
		triggers.OutcomeAny:       {tasks.Succeeded, tasks.Failed, tasks.TaskRejected},
	}
	return storage.FinishedFilter{Workflow: l.trigger.After, Project: l.trigger.Project, Statuses: statuses[l.trigger.Outcome]}
}

// Next returns the next task that ended. One whose work is on its way into a
// branch waits: what it starts may need that branch.
func (l *finishedLog) Next(ctx context.Context, cursor string) (*triggers.FinishedTask, string, error) {
	next, end, err := l.h.db.NextFinished(ctx, l.filter(), cursor)
	if err != nil || next.Task.ID == "" {
		return nil, end, err
	}
	delivery, err := l.h.lastDelivery(ctx, next.Task.ID)
	if err != nil || delivery != nil && delivery.State == client.IntegrationRunning {
		return nil, "", err
	}
	task, err := l.read(ctx, next)
	return &task, "", err
}

func (l *finishedLog) Task(ctx context.Context, id string) (triggers.FinishedTask, error) {
	task, err := l.h.db.Get(ctx, id)
	if err != nil {
		return triggers.FinishedTask{}, err
	}
	return l.read(ctx, storage.FinishedTask{Task: task})
}

// recent returns an item per task that ended, newest first.
func (l *finishedLog) recent(ctx context.Context) ([]triggers.Item, error) {
	last, err := l.h.db.RecentFinished(ctx, l.filter(), triggers.MaxRecent)
	if err != nil {
		return nil, err
	}
	items := make([]triggers.Item, len(last))
	for i, finished := range last {
		task, err := l.read(ctx, finished)
		if err != nil {
			return nil, err
		}
		items[i] = l.trigger.Finished.Item(task)
	}
	return items, nil
}

func (l *finishedLog) read(ctx context.Context, finished storage.FinishedTask) (triggers.FinishedTask, error) {
	task := finished.Task
	result := triggers.FinishedTask{ID: task.ID, Workflow: task.Workflow, Status: string(task.Status), Reason: task.Reason, At: finished.At}
	dec := json.NewDecoder(bytes.NewReader(task.Inputs))
	dec.UseNumber()
	if err := dec.Decode(&result.Inputs); err != nil {
		return result, fmt.Errorf("read the inputs of %s: %w", task.ID, err)
	}
	result.Title = cmp.Or(titleOf(result.Inputs), task.Workflow)
	if task.Delivery != nil {
		result.Branch, result.Commit = task.Delivery.Branch, task.Delivery.Commit
	}
	delivery, err := l.h.lastDelivery(ctx, task.ID)
	if err != nil {
		return result, err
	}
	if delivery != nil && delivery.State == client.IntegrationDelivered {
		// Its own branch is gone.
		result.Branch, result.Commit = delivery.Into, delivery.Commit
	}
	if result.Result, err = l.h.lastAnswer(ctx, task.ID); err != nil {
		return result, err
	}
	result.OwnChain, err = l.h.db.LedTo(ctx, l.id, task.ID)
	return result, err
}

// lastAnswer returns what the last agent step of a task answered.
func (h *Hub) lastAnswer(ctx context.Context, id string) (string, error) {
	events, err := h.db.Events(ctx, id, tasks.StepCompleted)
	if err != nil {
		return "", err
	}
	for _, event := range slices.Backward(events) {
		var evidence workflows.StepEvidence
		if err := json.Unmarshal(event.Data, &evidence); err != nil {
			return "", fmt.Errorf("decode %s event: %w", event.Kind, err)
		}
		if evidence.Output != "" {
			return evidence.Output, nil
		}
	}
	return "", nil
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
