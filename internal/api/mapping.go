package api

import (
	"github.com/NNull13/GoWorkerAI/client"
	"github.com/NNull13/GoWorkerAI/internal/tasks"
)

func wireTask(value tasks.Task) client.Task {
	result := client.Task{
		ID: value.ID, Seq: value.Seq, Revision: value.Revision,
		Workflow: value.Workflow, Project: value.Project, Inputs: value.Inputs,
		Status: client.TaskStatus(value.Status), Step: value.Step,
		AttemptID: value.AttemptID, Reason: value.Reason, Deduplicated: value.Deduplicated,
	}
	if value.Delivery != nil {
		result.Delivery = &client.Delivery{Branch: value.Delivery.Branch, Commit: value.Delivery.Commit}
	}
	return result
}

func wireRevision(value tasks.Revision) client.Revision {
	return client.Revision{ID: value.ID, Data: value.Data}
}

func wireEvent(value tasks.Event, taskID *string) client.Event {
	return client.Event{Seq: value.Seq, TaskID: taskID, Kind: string(value.Kind), Step: value.Step, Data: value.Data, At: value.At}
}

func wireApproval(value tasks.Approval) client.Approval {
	return client.Approval{
		ID: value.ID, TaskID: value.TaskID, AttemptID: value.AttemptID,
		Step: value.Step, Hash: value.Hash, Subject: value.Subject,
		State: client.ApprovalState(value.State), Expires: value.Expires,
	}
}

func wireList[Record, Wire any](values []Record, convert func(Record) Wire) []Wire {
	if values == nil {
		return nil
	}
	result := make([]Wire, len(values))
	for i, value := range values {
		result[i] = convert(value)
	}
	return result
}
