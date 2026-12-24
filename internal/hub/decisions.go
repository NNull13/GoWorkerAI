package hub

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/NNull13/GoWorkerAI/v2/client"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/patch"
	"github.com/NNull13/GoWorkerAI/v2/internal/manifest"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

// maxDecisionBytes bounds the record of a decision in an event.
const maxDecisionBytes = 32 << 10

// Who gave a decision its path.
const (
	// byRules says that the rules of the path were met, or those of no other one.
	byRules = "rules"
	// byUnknown says that a value was missing and the flow names the path for that.
	byUnknown = "unknown"
	// byPerson says that a value was missing and a person chose.
	byPerson = "person"
	// byRound says that an earlier round took the path and this one keeps it.
	byRound = "kept"
)

// decisionRecord is the data of a step_decided event. The question of a paused
// event is one without a path.
type decisionRecord struct {
	Step string `json:"step"`
	By   string `json:"by,omitempty"`
	workflows.Ruling
	// Now is the path that the rules give in a later round when it is not the
	// one that the task keeps.
	Now string `json:"now,omitempty"`
}

// data encodes the record. It drops the readings of the first paths when they
// do not fit, since the last ones explain the path.
func (r decisionRecord) data() (json.RawMessage, error) {
	for {
		data, err := json.Marshal(r)
		if err != nil || len(data) <= maxDecisionBytes || len(r.Readings) == 0 {
			return data, err
		}
		r.Readings = r.Readings[1:]
	}
}

// decisionError stops a task at a decision that only a person can take.
type decisionError struct {
	step     string
	question json.RawMessage
}

func (e *decisionError) Error() string {
	return "decision " + e.step + " needs a person, because a value is missing"
}

// pass moves the task over what no agent or command runs: the decision at
// position index, if it is one, and then the steps of the paths not taken. It
// adds the path to evidence.taken and returns the position of the next step.
// The cursor and the events move together, so a crash leaves the decision open
// or taken, never half way. readPatch reads the changes of the workspace.
func (h *Hub) pass(ctx context.Context, task tasks.Task, cfg workflows.Catalog, workflow workflows.Workflow, index int, evidence executionEvidence, readPatch func() ([]byte, error)) (int, error) {
	var events []tasks.Event
	next := index
	if step := workflow.Steps[index]; step.Decision != nil && workflow.Route(index, evidence.taken) == workflows.RouteRuns {
		record, err := h.decide(ctx, task, cfg, step, evidence, readPatch)
		if err != nil {
			return 0, err
		}
		data, err := record.data()
		if err != nil {
			return 0, err
		}
		events = append(events, tasks.Event{Kind: tasks.StepDecided, Step: index, Data: data})
		evidence.taken[step.ID] = record.Path
		next++
	}
	for ; next < len(workflow.Steps) && workflow.Route(next, evidence.taken) == workflows.RouteSkips; next++ {
		data, err := json.Marshal(decisionRecord{Step: workflow.Steps[next].ID})
		if err != nil {
			return 0, err
		}
		events = append(events, tasks.Event{Kind: tasks.StepSkipped, Step: next, Data: data})
	}
	if len(events) == 0 {
		return 0, fmt.Errorf("step %s depends on a decision that the task did not take", workflow.Steps[index].ID)
	}
	return next, h.db.PassSteps(ctx, task.ID, task.AttemptID, events)
}

// decide returns the path of a decision step. A path that the task took in an
// earlier round stays, whatever the rules give now, so that every round runs the
// same steps. It fails with a *decisionError when only a person can choose.
func (h *Hub) decide(ctx context.Context, task tasks.Task, cfg workflows.Catalog, step workflows.Step, evidence executionEvidence, readPatch func() ([]byte, error)) (decisionRecord, error) {
	kept, again := evidence.taken[step.ID]
	if !again {
		if err := h.requireStep(ctx, task, cfg, step.ID); err != nil {
			return decisionRecord{}, err
		}
	}
	var files []string
	if step.Decision.Reads(workflows.FilesField) {
		diff, err := readPatch()
		if err != nil {
			return decisionRecord{}, fmt.Errorf("step %s: read the changed files: %w", step.ID, err)
		}
		// Files that nobody could read are a missing value, not an empty list.
		if change := patch.Parse(diff); !change.Unread {
			files = change.Paths()
		}
	}
	record := decisionRecord{Step: step.ID, By: byRules, Ruling: step.Decision.Rule(step.Decision.Values(task.Inputs, evidence.latest, files))}
	switch {
	case again:
		if record.Path != kept {
			record.Now = record.Path
		}
		record.By, record.Path = byRound, kept
	case record.Path == "":
		record.By = ""
		question, err := record.data()
		if err != nil {
			return decisionRecord{}, err
		}
		return decisionRecord{}, &decisionError{step: step.ID, question: question}
	case len(record.Missing) > 0:
		record.By = byUnknown
	}
	return record, nil
}

// taken returns the paths that the task took so far.
func (h *Hub) taken(ctx context.Context, id string, workflow workflows.Workflow) (workflows.Taken, error) {
	if !workflow.Decides() {
		return nil, nil
	}
	events, err := h.db.Events(ctx, id, tasks.StepDecided)
	if err != nil {
		return nil, err
	}
	taken := workflows.Taken{}
	for _, event := range events {
		if err := keepPath(taken, event); err != nil {
			return nil, err
		}
	}
	return taken, nil
}

// keepPath adds the path of a step_decided event. The events of later rounds
// repeat it.
func keepPath(taken workflows.Taken, event tasks.Event) error {
	var record decisionRecord
	if err := json.Unmarshal(event.Data, &record); err != nil {
		return fmt.Errorf("decode %s event: %w", event.Kind, err)
	}
	taken[record.Step] = record.Path
	return nil
}

// ChoosePath takes a path, for a person, at the decision that a task waits on
// because a value is missing, and readies the task. No automatic decision calls
// it. It fails with storage.ErrConflict when the task does not wait on that
// decision, and with InputInvalid when the decision has no such path.
func (h *Hub) ChoosePath(ctx context.Context, id, decision, path string) (tasks.Task, error) {
	task, err := h.db.Get(ctx, id)
	if err != nil {
		return tasks.Task{}, err
	}
	if task.Status != tasks.Paused || task.Reason != tasks.PauseDecisionNeeded {
		return tasks.Task{}, storage.Describe(storage.ErrConflict, "task %s is %s and does not wait for a path", id, task.Status)
	}
	revision, err := h.db.Revision(ctx, task.Revision)
	if err != nil {
		return tasks.Task{}, err
	}
	cfg, err := h.catalog(revision)
	if err != nil {
		return tasks.Task{}, err
	}
	steps := cfg.Workflows[task.Workflow].Steps
	if task.Step >= len(steps) || steps[task.Step].Decision == nil {
		return tasks.Task{}, fmt.Errorf("task %s waits for a path at a step that is not a decision", id)
	}
	step := steps[task.Step]
	if step.ID != decision {
		return tasks.Task{}, storage.Describe(storage.ErrConflict, "task %s waits on decision %q, not on %q", id, step.ID, decision)
	}
	if _, ok := step.Decision.Path(path); !ok {
		names := make([]string, len(step.Decision.Paths))
		for i, p := range step.Decision.Paths {
			names[i] = p.Name
		}
		return tasks.Task{}, &Error{Kind: InputInvalid, Err: fmt.Errorf("decision %q has no path %q; it has %s", decision, path, strings.Join(names, ", "))}
	}
	record, err := h.question(ctx, id)
	if err != nil {
		return tasks.Task{}, err
	}
	record.Step, record.By, record.Path = step.ID, byPerson, path
	data, err := record.data()
	if err != nil {
		return tasks.Task{}, err
	}
	if err := h.db.ChoosePath(ctx, id, tasks.Event{Kind: tasks.StepDecided, Step: task.Step, Data: data}); err != nil {
		return tasks.Task{}, err
	}
	h.notify.signal()
	return h.db.Get(ctx, id)
}

// question returns what the task asked when it last paused.
func (h *Hub) question(ctx context.Context, id string) (decisionRecord, error) {
	events, err := h.db.Events(ctx, id, tasks.EventKind(tasks.Paused))
	if err != nil || len(events) == 0 {
		return decisionRecord{}, err
	}
	var data struct {
		Decision decisionRecord `json:"decision"`
	}
	if err := json.Unmarshal(events[len(events)-1].Data, &data); err != nil {
		return decisionRecord{}, fmt.Errorf("decode the question of task %s: %w", id, err)
	}
	return data.Decision, nil
}

// Decisions returns the paths that the task took, in order, and the decision
// that it waits on, or nil.
func (h *Hub) Decisions(ctx context.Context, task tasks.Task) ([]client.TaskDecision, *client.TaskDecision, error) {
	events, err := h.db.Events(ctx, task.ID, tasks.StepDecided)
	if err != nil {
		return nil, nil, err
	}
	waits := task.Status == tasks.Paused && task.Reason == tasks.PauseDecisionNeeded
	if len(events) == 0 && !waits {
		return nil, nil, nil
	}
	// The labels and the paths to choose from come from the task's own revision.
	// A revision that cannot be read any more leaves them out.
	var workflow workflows.Workflow
	if revision, err := h.db.Revision(ctx, task.Revision); err == nil {
		if cfg, err := h.catalog(revision); err == nil {
			workflow = cfg.Workflows[task.Workflow]
		}
	}
	taken := make([]client.TaskDecision, 0, len(events))
	for _, event := range events {
		decision, err := wireDecision(event.Data)
		if err != nil {
			return nil, nil, err
		}
		if step, _, _ := workflow.Step(decision.Step); step.Decision != nil {
			path, _ := step.Decision.Path(decision.Path)
			decision.Label = path.Label
		}
		taken = append(taken, decision)
	}
	if !waits {
		return taken, nil, nil
	}
	record, err := h.question(ctx, task.ID)
	if err != nil {
		return nil, nil, err
	}
	data, err := json.Marshal(record)
	if err != nil {
		return nil, nil, err
	}
	question, err := wireDecision(data)
	if err != nil {
		return nil, nil, err
	}
	if step, _, _ := workflow.Step(question.Step); step.Decision != nil {
		for _, path := range step.Decision.Paths {
			question.Paths = append(question.Paths, client.DecisionPath{Name: path.Name, Label: path.Label, Finish: path.Finish})
		}
	}
	return taken, &question, nil
}

// TryDecision returns the path that a decision step gives for the values, with
// the evaluator that tasks use. It reads and stores nothing.
func TryDecision(step json.RawMessage, values map[string]json.RawMessage) (client.TaskDecision, error) {
	decision, err := manifest.ParseDecision(step)
	if err != nil {
		return client.TaskDecision{}, &Error{Kind: ConfigInvalid, Err: err}
	}
	ruling, err := decision.Try(values)
	if err != nil {
		return client.TaskDecision{}, &Error{Kind: InputInvalid, Err: err}
	}
	record := decisionRecord{By: byRules, Ruling: ruling}
	switch {
	case ruling.Path == "":
		record.By = ""
	case len(ruling.Missing) > 0:
		record.By = byUnknown
	}
	data, err := json.Marshal(record)
	if err != nil {
		return client.TaskDecision{}, err
	}
	tried, err := wireDecision(data)
	if err != nil {
		return client.TaskDecision{}, err
	}
	path, _ := decision.Path(ruling.Path)
	tried.Label = path.Label
	return tried, nil
}

// wireDecision reads the record of a decision, which has the names of the wire
// type.
func wireDecision(data []byte) (client.TaskDecision, error) {
	var decision client.TaskDecision
	if err := json.Unmarshal(data, &decision); err != nil {
		return client.TaskDecision{}, fmt.Errorf("decode a decision: %w", err)
	}
	return decision, nil
}
