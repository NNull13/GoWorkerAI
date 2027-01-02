package reading

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"

	"github.com/NNull13/GoWorkerAI/v2/client"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/patch"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/statedir"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

// Result returns what the task gives back: its answer, the files that it
// changed, where its work is, and what its actions did. A task that did not
// finish has what it made so far.
func (h *Reader) Result(ctx context.Context, id string) (client.TaskResult, error) {
	task, err := h.Store.Get(ctx, id)
	if err != nil {
		return client.TaskResult{}, err
	}
	events, err := h.Store.Events(ctx, id, tasks.StepCompleted, tasks.FixAttemptCompleted)
	if err != nil {
		return client.TaskResult{}, err
	}
	result := client.TaskResult{
		Task: task.ID, Workflow: task.Workflow, Project: task.Project, Status: client.TaskStatus(task.Status), Reason: task.Reason,
		Finished: task.Status.Terminal(), ChangedFiles: []string{}, Actions: []client.ActionResult{},
	}
	if task.Delivery != nil {
		result.Branch, result.Commit = task.Delivery.Branch, task.Delivery.Commit
	}
	if result.AnswerNeeded, err = h.openQuestion(ctx, task); err != nil {
		return client.TaskResult{}, err
	}
	last := make(map[string]workflows.StepEvidence)
	report := ""
	for _, event := range events {
		var step workflows.StepEvidence
		if err := json.Unmarshal(event.Data, &step); err != nil {
			return client.TaskResult{}, fmt.Errorf("decode %s event: %w", event.Kind, err)
		}
		last[step.Step] = step
		if step.Report != "" {
			report = step.Report
		}
	}
	h.addChangedFiles(&result, report)

	// The steps come from the task's own revision. One that cannot be read any
	// more leaves the answer out.
	cat, err := h.Catalogs.PinnedCatalog(ctx, task.Revision)
	if err != nil {
		log.Printf("result of task %s: read its configuration: %v", id, err)
		return result, ctx.Err()
	}
	flow, _ := cat.FindWorkflow(task.Workflow)
	for _, step := range flow.Steps {
		if done, ok := last[step.ID]; ok && step.Kind == workflows.StepAction {
			result.Actions = append(result.Actions, client.ActionResult{Step: step.ID, Name: step.Tool, Skipped: done.Skipped, Data: json.RawMessage(done.Output)})
		}
	}
	step, ok := flow.ResultStep(func(step workflows.Step) bool { _, ran := last[step.ID]; return ran })
	if !ok {
		return result, nil
	}
	answer := last[step.ID]
	result.Step = step.ID
	if answer.Handoff {
		result.Data = json.RawMessage(answer.Output)
		return result, nil
	}
	if result.Text, result.TextTruncated, err = h.readAnswer(id, answer.Log); err != nil {
		// A task from before the answers were kept, or one whose files were
		// pruned, has only the end of the answer in its evidence.
		result.Text, result.TextTruncated = answer.Answer(), true
	}
	return result, nil
}

// addChangedFiles lists the files of the last diff. One that cannot be read,
// as after a prune, leaves the list out.
func (h *Reader) addChangedFiles(result *client.TaskResult, report string) {
	if report == "" {
		return
	}
	diff, err := h.readDiff(result.Task, report)
	if err != nil {
		result.FilesUnknown = true
		return
	}
	change := patch.Parse(diff)
	result.FilesUnknown = change.Unread
	if files := change.Paths(); len(files) > 0 {
		result.ChangedFiles = files[:min(len(files), client.MaxResultFiles)]
		result.FilesOmitted = len(files) - len(result.ChangedFiles)
	}
}

func (h *Reader) readAnswer(id, logRel string) (text string, truncated bool, err error) {
	file, size, err := h.openArtifact(id, statedir.AnswerPath(logRel))
	if err != nil {
		return "", false, err
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, statedir.MaxAnswerBytes))
	return string(data), size >= statedir.MaxAnswerBytes, err
}
