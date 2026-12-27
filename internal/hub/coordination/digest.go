package coordination

import (
	"context"
	"encoding/json"

	"github.com/NNull13/GoWorkerAI/v2/internal/hub/evidence"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

// DigestChild is one row of the coordinator digest's children table.
// JSON tags define the canonical bytes of the digest sent to the agent.
type DigestChild struct {
	ID       string `json:"id"`
	Workflow string `json:"workflow"`
	// Project is empty for a child in the coordinator's own project.
	Project string `json:"project,omitempty"`
	Status  string `json:"status"`
	// Waits says that a person has not approved the start of the child yet.
	Waits    string `json:"waits_for,omitempty"`
	BoardID  string `json:"board_id,omitempty"`
	Verdict  string `json:"verdict,omitempty"`
	Decision string `json:"decision,omitempty"`
	Delivery string `json:"delivery,omitempty"`
}

// RenderDigest builds the deterministic coordinator digest: the children
// table with each child's current status and its newest mailbox entry's
// verdict and decision, the mailbox entries this wake consumed, and the notes
// kept from the previous turn.
func (h *Coordinator) RenderDigest(ctx context.Context, task tasks.Task, wake workflows.Wake, round evidence.Round) (string, error) {
	_, rails, err := h.Catalogs.TaskRails(ctx, task)
	if err != nil {
		return "", err
	}
	ids, err := h.Store.Children(ctx, task.ID)
	if err != nil {
		return "", err
	}
	mailbox, err := h.Store.MailboxRound(ctx, task.ID, round.Through[0], round.Through[1])
	if err != nil {
		return "", err
	}
	latest := make(map[string]DigestChild, len(ids))
	for _, data := range mailbox.Latest {
		var entry DigestChild
		var fields struct {
			Child string `json:"child"`
		}
		if json.Unmarshal(data, &fields) != nil || json.Unmarshal(data, &entry) != nil {
			continue
		}
		latest[fields.Child] = entry
	}
	children := make([]DigestChild, 0, len(ids))
	for _, id := range ids {
		child, err := h.Store.Get(ctx, id)
		if err != nil {
			return "", err
		}
		if tasks.IsParallelWorkflow(child.Workflow) {
			continue // The coordinator did not launch it: it is part of this task.
		}
		row := latest[id]
		row.ID, row.Workflow, row.Status = child.ID, child.Workflow, string(child.Status)
		if child.WaitsToStart() {
			row.Waits = child.Reason
		}
		if child.Project != task.Project {
			row.Project = child.Project
		}
		if row.BoardID == "" {
			var inputs map[string]any
			_ = json.Unmarshal(child.Inputs, &inputs)
			row.BoardID, _ = inputs["board_id"].(string)
		}
		if child.Delivery != nil {
			row.Delivery = child.Delivery.Branch
		}
		children = append(children, row)
	}
	events := mailbox.Events
	if events == nil {
		events = []json.RawMessage{}
	}
	// JSON tags define the canonical bytes of the digest sent to the agent.
	data, err := json.Marshal(struct {
		Wake     int               `json:"wake"`
		MaxWakes int               `json:"max_wakes"`
		Children []DigestChild     `json:"children"`
		Events   []json.RawMessage `json:"events"`
		Notes    string            `json:"notes,omitempty"`
	}{round.Wake, rails.Budgets.Wakes(wake.MaxWakes), children, events, round.Notes})
	return string(data), err
}
