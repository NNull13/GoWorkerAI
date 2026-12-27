package sessions

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/hub/fault"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	"github.com/NNull13/GoWorkerAI/v2/internal/tools"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

type followUpRecord struct {
	ChildID string `json:"child_id"`
	Source  string `json:"source"`
}

type agentNoteRecord struct {
	Text string `json:"text"`
}

// AgentLaunch is the task that an agent asks for.
type AgentLaunch struct {
	Workflow string
	// Project is empty for the project of the task that launches.
	Project    string
	Inputs     json.RawMessage
	BaseTask   string
	Acceptance string
}

// AgentSubmitTask queues a child task with source agent/<task_id>, in the same
// project or in another one that the grant lists.
// The calling profile must hold the task.submit grant with workflow listed in
// its definition; otherwise it fails with tools.ErrNotGranted. An identical
// call from the same parent returns the existing child, marked Deduplicated,
// before the child limit of the definition and the rails is counted. A base task must belong to the
// caller's mission: the tasks that descend from the same first one.
func (h *Sessions) AgentSubmitTask(ctx context.Context, session AgentSession, launch AgentLaunch) (tasks.Task, error) {
	ctx, active, release, err := h.agentOperation(ctx, session)
	if err != nil {
		return tasks.Task{}, err
	}
	defer release()
	grant, ok := active.catalog.SubmitGrant(session.Profile)
	if !ok || !slices.Contains(grant.Workflows, launch.Workflow) {
		return tasks.Task{}, fmt.Errorf("%w: %s may not submit workflow %q", tools.ErrNotGranted, workflows.TaskSubmitTool, launch.Workflow)
	}
	project := cmp.Or(launch.Project, session.Project)
	if !grant.Reaches(session.Project, project) {
		return tasks.Task{}, fmt.Errorf("%w: %s may not submit to project %q", tools.ErrNotGranted, workflows.TaskSubmitTool, project)
	}
	parent, err := h.Store.Get(ctx, session.TaskID)
	if err != nil {
		return tasks.Task{}, err
	}
	if launch.BaseTask != "" {
		if err := h.Intake.CheckSameMission(ctx, parent, launch.BaseTask); err != nil {
			return tasks.Task{}, err
		}
	}
	_, rails, err := h.Catalogs.TaskRails(ctx, parent)
	if err != nil {
		return tasks.Task{}, err
	}
	steps := active.catalog.TaskWorkflow(parent.Project, parent.Workflow).Steps
	task, _, err := h.Intake.Submit(ctx, storage.Request{
		Workflow:      launch.Workflow,
		Project:       project,
		Inputs:        launch.Inputs,
		Source:        "agent",
		ParentTaskID:  session.TaskID,
		BaseTaskID:    launch.BaseTask,
		Acceptance:    launch.Acceptance,
		FollowUpLimit: rails.Budgets.Children(grant.ChildLimit()),
		// Only a wake step reads its children's mailbox entries.
		Mailbox: parent.Step < len(steps) && steps[parent.Step].Wake != nil,
	})
	if err != nil {
		return tasks.Task{}, err
	}
	if task.ParentID != session.TaskID {
		// The request key belongs to a task launched by someone else.
		return tasks.Task{}, &fault.Error{Kind: fault.IdempotencyConflict, Err: errors.New("request key belongs to another task")}
	}
	// The child is already durable. Persist its lineage before releasing the lease,
	// even when the calling invocation has been cancelled in the meantime.
	auditCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if task.Deduplicated {
		// A retried call records the lineage only if the first call could not.
		followUps, err := h.followUpEvents(auditCtx, session.TaskID)
		if err != nil {
			return tasks.Task{}, err
		}
		if slices.ContainsFunc(followUps, func(rec followUpRecord) bool { return rec.ChildID == task.ID }) {
			return task, nil
		}
	}
	data, err := json.Marshal(followUpRecord{ChildID: task.ID, Source: "agent/" + session.TaskID})
	if err != nil {
		return tasks.Task{}, err
	}
	if err := h.Store.RecordAgentEvents(auditCtx, session.TaskID, session.AttemptID, []tasks.Event{{
		Kind: tasks.AgentFollowUp,
		Data: data,
	}}); err != nil {
		return tasks.Task{}, err
	}
	return task, nil
}

// AgentTaskStatus returns the status of the agent's own task or one of its child tasks.
func (h *Sessions) AgentTaskStatus(ctx context.Context, session AgentSession, taskID string) (tasks.Task, string, error) {
	ctx, _, release, err := h.agentOperation(ctx, session)
	if err != nil {
		return tasks.Task{}, "", err
	}
	defer release()
	task, err := h.Store.Get(ctx, taskID)
	if err != nil {
		return tasks.Task{}, "", err
	}
	if taskID == session.TaskID {
		return task, "", nil
	}
	if task.ParentID != session.TaskID {
		return tasks.Task{}, "", storage.ErrNotFound
	}
	switch task.Source {
	case "agent":
		return task, "agent/" + task.ParentID, nil
	case tasks.SourceWorkflow:
		return task, task.Source, nil
	default:
		return tasks.Task{}, "", storage.ErrNotFound
	}
}

func (h *Sessions) followUpEvents(ctx context.Context, parentID string) ([]followUpRecord, error) {
	events, err := h.Store.Events(ctx, parentID, tasks.AgentFollowUp)
	if err != nil {
		return nil, err
	}
	out := make([]followUpRecord, 0, len(events))
	for _, ev := range events {
		var rec followUpRecord
		if err := json.Unmarshal(ev.Data, &rec); err == nil && rec.ChildID != "" {
			out = append(out, rec)
		}
	}
	return out, nil
}

// AgentAddNote appends a bounded note event to the agent's task.
func (h *Sessions) AgentAddNote(ctx context.Context, session AgentSession, text string) error {
	ctx, _, release, err := h.agentOperation(ctx, session)
	if err != nil {
		return err
	}
	defer release()
	if strings.TrimSpace(text) == "" {
		return &fault.Error{Kind: fault.InputInvalid, Err: errors.New("note text must not be empty")}
	}
	if len(text) > MaxAgentNoteBytes {
		return &fault.Error{Kind: fault.InputInvalid, Err: fmt.Errorf("note text exceeds %d bytes", MaxAgentNoteBytes)}
	}
	data, err := json.Marshal(agentNoteRecord{Text: text})
	if err != nil {
		return err
	}
	if len(data) > storage.MaxAgentEventBytes {
		return &fault.Error{Kind: fault.InputInvalid, Err: fmt.Errorf("note payload exceeds %d bytes", storage.MaxAgentEventBytes)}
	}
	return h.Store.RecordAgentEvents(ctx, session.TaskID, session.AttemptID, []tasks.Event{{
		Kind: tasks.AgentNote,
		Data: data,
	}})
}
