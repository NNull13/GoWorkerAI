package main

import "github.com/NNull13/GoWorkerAI/client"

func viewTask(t client.Task) task {
	return task{
		ID:           t.ID,
		Seq:          t.Seq,
		Revision:     t.Revision,
		Workflow:     t.Workflow,
		Project:      t.Project,
		Inputs:       t.Inputs,
		Status:       string(t.Status),
		Step:         t.Step,
		AttemptID:    t.AttemptID,
		Reason:       t.Reason,
		Deduplicated: t.Deduplicated,
	}
}

func viewEvents(events []client.Event) []event {
	out := make([]event, len(events))
	for i, e := range events {
		out[i] = event{Seq: e.Seq, Kind: e.Kind, Step: e.Step, Data: e.Data, At: e.At}
	}
	return out
}

func viewApproval(a client.Approval) approval {
	return approval{
		ID:        a.ID,
		TaskID:    a.TaskID,
		AttemptID: a.AttemptID,
		Step:      a.Step,
		Hash:      a.Hash,
		Subject:   a.Subject,
		State:     string(a.State),
		Expires:   a.Expires,
	}
}

func viewTasks(tasks []client.Task) []task {
	out := make([]task, len(tasks))
	for i, t := range tasks {
		out[i] = viewTask(t)
	}
	return out
}

func viewApprovals(approvals []client.Approval) []approval {
	out := make([]approval, len(approvals))
	for i, a := range approvals {
		out[i] = viewApproval(a)
	}
	return out
}
