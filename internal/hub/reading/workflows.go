package reading

import (
	"context"
	"errors"
	"maps"
	"slices"

	"github.com/NNull13/GoWorkerAI/v2/client"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

// Workflows lists what the active configuration can do. Without a configuration
// the list is empty.
func (h *Reader) Workflows(ctx context.Context) (client.WorkflowList, error) {
	list := client.WorkflowList{Workflows: []client.WorkflowInfo{}}
	cat, err := h.Catalogs.ActiveCatalog(ctx)
	if errors.Is(err, storage.ErrNotFound) {
		return list, nil
	}
	if err != nil {
		return client.WorkflowList{}, err
	}
	for _, name := range slices.Sorted(maps.Keys(cat.Workflows)) {
		list.Workflows = append(list.Workflows, workflowInfo(cat, cat.Workflows[name]))
	}
	return list, nil
}

func workflowInfo(cat workflows.Catalog, flow workflows.Workflow) client.WorkflowInfo {
	info := client.WorkflowInfo{
		Name: flow.ID, Description: flow.Description, Projects: append([]string{}, flow.Projects...),
		Inputs: wireFields(flow.Inputs), StartsFrom: flow.StartsFrom, Returns: []client.WorkflowField{}, Actions: []string{},
	}
	if step, ok := flow.ResultStep(func(workflows.Step) bool { return true }); ok && step.Output != nil {
		info.Returns = wireFields(step.Output.Fields)
	}
	for _, step := range flow.AllSteps() {
		switch step.Kind {
		case workflows.StepAgent:
			info.ChangesFiles = info.ChangesFiles || slices.ContainsFunc(cat.StepProfiles(step), func(profile string) bool {
				return workflows.CanEdit(cat.Profiles[profile].Access)
			})
		case workflows.StepApproval:
			info.NeedsPerson = info.NeedsPerson || slices.ContainsFunc(flow.Projects, func(project string) bool {
				return workflows.GatePolicy(cat, project, flow.ID, step) != workflows.ApprovalNever
			})
		case workflows.StepAction:
			info.NeedsPerson = info.NeedsPerson || step.Ask != workflows.AskNever
			if !slices.Contains(info.Actions, step.Tool) {
				info.Actions = append(info.Actions, step.Tool)
			}
		}
	}
	return info
}

func wireFields(fields []workflows.Input) []client.WorkflowField {
	out := make([]client.WorkflowField, len(fields))
	for i, field := range fields {
		out[i] = client.WorkflowField{
			Name: field.Name, Description: field.Description, Type: string(field.Type), Required: field.Required,
			MaxBytes: field.MaxBytes, Enum: field.Enum, MaxItems: field.MaxItems,
		}
		if len(field.Fields) > 0 {
			out[i].Fields = wireFields(field.Fields)
		}
	}
	return out
}
