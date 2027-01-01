package reading

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/NNull13/GoWorkerAI/v2/client"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/statedir"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

// TaskLogs lists the logs of a task in the order they were written. A task
// whose artifacts were pruned has none.
func (h *Reader) TaskLogs(ctx context.Context, id string) ([]client.TaskLog, error) {
	logs, kinds, err := h.taskLogs(ctx, id)
	if err != nil {
		return nil, err
	}
	listed := make([]client.TaskLog, len(logs))
	for i := range logs {
		listed[i] = wireLog(&logs[i], kinds)
	}
	return listed, nil
}

// TaskLog reads the end of one log of a task: the latest of the step unless
// the options name a round or a repair. At most client.MaxLogTail bytes come
// back, cut at a line boundary or, inside a longer line, at a character.
func (h *Reader) TaskLog(ctx context.Context, id string, opts client.TaskLogOptions) (client.TaskLogText, error) {
	logs, kinds, err := h.taskLogs(ctx, id)
	if err != nil {
		return client.TaskLogText{}, err
	}
	var chosen *statedir.Log
	for i := range logs {
		log := &logs[i]
		if log.Step != opts.Step || (opts.Round != 0 && log.Round != opts.Round) || (opts.Repair != nil && log.Repair != *opts.Repair) {
			continue
		}
		// The repair and round decide, not the file time, which a copied or
		// restored state directory does not keep.
		if chosen == nil || cmp.Or(cmp.Compare(log.Repair, chosen.Repair), cmp.Compare(log.Round, chosen.Round)) >= 0 {
			chosen = log
		}
	}
	if chosen == nil {
		return client.TaskLogText{}, fmt.Errorf("task %s has no log for step %q: it was pruned or never written: %w", id, opts.Step, storage.ErrNotFound)
	}
	text, truncated, err := statedir.ReadTail(chosen.Path, cmp.Or(opts.Tail, client.MaxLogTail))
	if errors.Is(err, os.ErrNotExist) {
		return client.TaskLogText{}, fmt.Errorf("the log of step %q of task %s was pruned: %w", opts.Step, id, storage.ErrNotFound)
	}
	if err != nil {
		return client.TaskLogText{}, fmt.Errorf("read the log of step %q of task %s: %w", opts.Step, id, err)
	}
	return client.TaskLogText{TaskLog: wireLog(chosen, kinds), Text: text, Truncated: truncated}, nil
}

// taskLogs lists the logs of the task and the kind of each of its steps.
func (h *Reader) taskLogs(ctx context.Context, id string) ([]statedir.Log, map[string]workflows.StepKind, error) {
	task, err := h.Store.Get(ctx, id)
	if err != nil {
		return nil, nil, err
	}
	kinds, err := h.stepKinds(ctx, task.Revision, task.Workflow)
	if err != nil {
		return nil, nil, err
	}
	logs, err := h.Files.Logs(task.ID)
	if err != nil {
		return nil, nil, fmt.Errorf("read the artifacts of task %s: %w", id, err)
	}
	return logs, kinds, nil
}

// stepKinds returns the kind of each step of the workflow as the task's pinned
// configuration defines it.
func (h *Reader) stepKinds(ctx context.Context, revisionID, workflow string) (map[string]workflows.StepKind, error) {
	revision, err := h.Store.Revision(ctx, revisionID)
	if err != nil {
		return nil, err
	}
	pinned, err := h.Catalogs.Catalog(revision)
	if err != nil {
		return nil, fmt.Errorf("read the pinned configuration: %w", err)
	}
	kinds := map[string]workflows.StepKind{}
	flow, _ := pinned.FindWorkflow(workflow)
	for _, step := range flow.Steps {
		kinds[step.ID] = step.Kind
	}
	return kinds, nil
}

func wireLog(log *statedir.Log, kinds map[string]workflows.StepKind) client.TaskLog {
	kind := client.LogAgent
	switch {
	case strings.HasSuffix(log.Step, ".lint"):
		kind = client.LogLint
	case log.Step == "deliver":
		kind = client.LogDeliver
	case log.Step == statedir.SetupLog:
		kind = client.LogSetup
	case kinds[log.Step] == workflows.StepCheck:
		kind = client.LogCheck
	case kinds[log.Step] == workflows.StepTool, kinds[log.Step] == workflows.StepAction:
		kind = client.LogTool
	}
	return client.TaskLog{Step: log.Step, Round: log.Round, Repair: log.Repair, Kind: kind, Size: log.Size, At: log.At}
}
