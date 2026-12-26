package execution

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/NNull13/GoWorkerAI/v2/internal/hub/execution/handoff"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/intake"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/statedir"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

func (r *TaskRun) sendWork(ctx context.Context, step workflows.Step, index int) (int, tasks.Status, error) {
	sent, batch, err := r.sentTasks(ctx, step.ID, index)
	if err != nil {
		return 0, "", err
	}
	if sent == nil {
		if step.Kind == workflows.StepParallel {
			sent, err = r.startParallel(ctx, step, index)
		} else {
			sent, err = r.startSend(ctx, step, index, batch)
		}
		if errors.Is(err, storage.ErrAutonomyPaused) {
			return r.parkSend(ctx, nil)
		}
		if err != nil {
			return 0, "", err
		}
		if err := r.record(ctx, tasks.TasksSent, index, tasks.SentTasks{Step: step.ID, Tasks: sent, Wait: step.Send.Waits()}); err != nil {
			return 0, "", err
		}
	}
	children := make([]tasks.Task, 0, len(sent))
	for _, id := range sent {
		child, err := r.Runner.Store.Get(ctx, id)
		if err != nil {
			return 0, "", err
		}
		if step.Send.Waits() && !child.Status.Terminal() {
			return r.parkSend(ctx, sent)
		}
		children = append(children, child)
	}
	// A failed child that stops the step leaves the workspace as it is.
	answer, err := r.sendAnswer(ctx, step, children)
	if err != nil {
		return 0, "", err
	}
	if step.Kind == workflows.StepParallel {
		if err := r.joinParallel(ctx, index, children); err != nil {
			return 0, "", err
		}
	}
	snapshot, diff, err := r.Tree.Snapshot(ctx)
	if err != nil {
		return 0, "", fmt.Errorf("capture workspace: %w", err)
	}
	data := workflows.StepEvidence{Step: step.ID, Snapshot: snapshot, Output: string(answer), Handoff: true}
	if step.Kind == workflows.StepParallel {
		report := filepath.Join(r.Tree.Artifacts, step.ID+"-"+snapshot+".diff")
		if err := statedir.WriteFile(report, diff); err != nil {
			return 0, "", err
		}
		if data.Report, err = r.Runner.Files.Relative(report); err != nil {
			return 0, "", err
		}
	}
	next, err := r.complete(ctx, step, index, data, "")
	if err == nil && step.Kind == workflows.StepParallel {
		r.dropSnapshots(ctx)
	}
	return next, "", err
}

func (r *TaskRun) parkSend(ctx context.Context, sent []string) (int, tasks.Status, error) {
	if err := r.Runner.Store.ParkSend(ctx, r.task.ID, r.task.AttemptID, sent, r.output.Pending...); err != nil {
		return 0, "", err
	}
	r.output.Pending = nil
	r.Runner.Notify.Signal()
	return 0, tasks.Waiting, nil
}

// startSend admits the tasks of the step. The first run of a round records what
// to send before it sends anything; one that was cut goes on from that record,
// whatever the configuration says now.
func (r *TaskRun) startSend(ctx context.Context, step workflows.Step, index int, batch tasks.SendBatch) ([]string, error) {
	var items []intake.SentItem
	if batch.Revision != "" {
		path, err := r.Runner.Files.Absolute(batch.Items)
		if err != nil {
			return nil, err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return nil, fmt.Errorf("read the batch of step %s: %w", step.ID, err)
		}
		if digest(data) != batch.Digest {
			return nil, fmt.Errorf("the batch of step %s changed after it was recorded", step.ID)
		}
		if err := json.Unmarshal(data, &items); err != nil {
			return nil, err
		}
		return r.Runner.Intake.SubmitSend(ctx, r.task, batch, items)
	}
	batch, items, err := r.Runner.Intake.ResolveSend(ctx, r.task, r.Cfg, step, r.evidence.Latest)
	if err != nil {
		return nil, err
	}
	data, err := json.Marshal(items)
	if err != nil {
		return nil, err
	}
	batch.Digest = digest(data)
	path := filepath.Join(r.Tree.Artifacts, ".send-"+batch.Digest[:16]+".json")
	if batch.Items, err = r.Runner.Files.Relative(path); err != nil {
		return nil, err
	}
	if err := statedir.WriteFile(path, data); err != nil {
		return nil, err
	}
	if err := r.record(ctx, tasks.WorkflowSending, index, batch); err != nil {
		return nil, err
	}
	return r.Runner.Intake.SubmitSend(ctx, r.task, batch, items)
}

func digest(data []byte) string { return fmt.Sprintf("%x", sha256.Sum256(data)) }

// sentTasks reads what this round of a step sent, or else the batch that it was
// sending. A completed round leaves its children in the audit log but resolves
// inputs afresh when run again.
func (r *TaskRun) sentTasks(ctx context.Context, step string, index int) (sent []string, batch tasks.SendBatch, err error) {
	events, err := r.Runner.Store.Events(ctx, r.task.ID, tasks.TasksSent, tasks.WorkflowSending, tasks.StepCompleted)
	if err != nil {
		return nil, batch, err
	}
	for _, event := range slices.Backward(events) {
		if event.Step != index {
			continue
		}
		switch event.Kind {
		case tasks.StepCompleted:
			return nil, batch, nil
		case tasks.WorkflowSending:
			var sending tasks.SendBatch
			if err := json.Unmarshal(event.Data, &sending); err != nil {
				return nil, batch, err
			}
			if sending.Step == step {
				batch = sending
			}
			return nil, batch, nil
		case tasks.TasksSent:
			var sent tasks.SentTasks
			if err := json.Unmarshal(event.Data, &sent); err != nil {
				return nil, batch, err
			}
			if sent.Step == step {
				return sent.Tasks, batch, nil
			}
		}
	}
	return nil, batch, nil
}

func (r *TaskRun) sendAnswer(ctx context.Context, step workflows.Step, children []tasks.Task) ([]byte, error) {
	send := step.Send
	rows := make([]map[string]string, 0, len(children))
	answer := map[string]any{"total": len(children), "tasks": rows}
	if !send.Waits() {
		for _, child := range children {
			rows = append(rows, map[string]string{"id": child.ID, "title": child.Title()})
		}
		answer["tasks"] = rows
		return json.Marshal(answer)
	}
	failed := make([]string, 0, len(children))
	for _, child := range children {
		if child.Status != tasks.Succeeded {
			failed = append(failed, child.ID)
		}
	}
	if len(failed) > 0 && send.OnFailure != "continue" {
		return nil, fmt.Errorf("sent_task_failed: %d of %d tasks failed (%s)", len(failed), len(children), strings.Join(failed, ", "))
	}
	for _, child := range children {
		row := map[string]string{"id": child.ID, "title": child.Title(), "status": string(child.Status), "branch": "", "reason": clipSendText(child.Reason, 128), "result": ""}
		if child.Delivery != nil {
			row["branch"] = clipSendText(child.Delivery.Branch, 128)
		}
		if step.Kind == workflows.StepParallel {
			row["branch_name"], row["title"] = child.Branch()
		}
		rows = append(rows, row)
	}
	answer["tasks"], answer["succeeded"], answer["failed"], answer["ok"] = rows, len(children)-len(failed), len(failed), len(failed) == 0
	single := send.ForEach == "" && len(rows) == 1
	if single {
		row := rows[0]
		answer["task"], answer["status"], answer["branch"], answer["result"] = row["id"], row["status"], row["branch"], ""
	}
	base, err := json.Marshal(answer)
	if err != nil || len(rows) == 0 {
		return base, err
	}
	copies := len(rows)
	if single {
		copies++
	}
	// The handoff is itself a JSON string in the durable evidence. Budget
	// for the second layer of escaping and the fields around that string.
	encoded, err := json.Marshal(string(base))
	if err != nil {
		return nil, err
	}
	share := (maxStoredAnswer - len(encoded)) / copies
	for i, child := range children {
		result, err := r.childAnswer(ctx, child)
		if err != nil {
			return nil, err
		}
		rows[i]["result"] = clipSendText(result, share)
	}
	if single {
		answer["result"] = rows[0]["result"]
	}
	return json.Marshal(answer)
}

// maxStoredAnswer bounds an answer as the evidence of its step stores it: a JSON
// string, whose quotes, line breaks and backslashes take more room. The rest of
// the 64 KiB is for the other fields of the evidence.
const maxStoredAnswer = workflows.MaxToolAnswer - 1024

// checkStored refuses an answer that is within its own limit and does not fit in
// the evidence, so that whoever wrote it can write a shorter one.
func checkStored(answer []byte) error {
	stored, err := json.Marshal(string(answer))
	if err != nil {
		return err
	}
	if len(stored) > maxStoredAnswer {
		return handoff.Invalid(fmt.Sprintf("it takes %d bytes once its quotes, line breaks and backslashes are escaped to store it, and at most %d fit; write a shorter one", len(stored), maxStoredAnswer))
	}
	return nil
}

// clipSendText counts bytes after escaping for both the handoff and the
// evidence that wraps it.
func clipSendText(text string, limit int) string {
	const marker = " [clipped]"
	used := 0
	cut := 0
	for i, ch := range text {
		encoded, _ := json.Marshal(string(ch))
		escaped, _ := json.Marshal(string(encoded[1 : len(encoded)-1]))
		used += len(escaped) - 2
		if used > limit {
			if limit < len(marker) {
				return ""
			}
			return text[:cut] + marker
		}
		if used <= limit-len(marker) {
			cut = i + utf8.RuneLen(ch)
		}
	}
	return text
}

func (r *TaskRun) childAnswer(ctx context.Context, child tasks.Task) (string, error) {
	revision, err := r.Runner.Store.Revision(ctx, child.Revision)
	if err != nil {
		return "", err
	}
	catalog, err := r.Runner.Catalogs.Catalog(revision)
	if err != nil {
		return "", err
	}
	flow, _ := catalog.FindWorkflow(child.Workflow)
	events, err := r.Runner.Store.Events(ctx, child.ID, tasks.StepCompleted, tasks.FixAttemptCompleted, tasks.AgentMessage)
	if err != nil {
		return "", err
	}
	for _, event := range slices.Backward(events) {
		if event.Step >= len(flow.Steps) {
			continue
		}
		switch flow.Steps[event.Step].Kind {
		case workflows.StepAgent:
		case workflows.StepWorkflow, workflows.StepTool:
			// A branch can end with one, and its parent has no other way to read it.
			if !tasks.IsParallelWorkflow(child.Workflow) {
				continue
			}
		default:
			continue
		}
		var data struct {
			Output string `json:"output"`
			Text   string `json:"text"`
		}
		if err := json.Unmarshal(event.Data, &data); err != nil {
			return "", err
		}
		if data.Output != "" {
			return data.Output, nil
		}
		if data.Text != "" {
			return data.Text, nil
		}
	}
	return "", nil
}
