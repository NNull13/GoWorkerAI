package app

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
		ResumeAt:     t.ResumeAt,
		Delivery:     t.Delivery,
		Integration:  t.Integration,
		Steps:        t.Steps,
		Deduplicated: t.Deduplicated,
		Handled:      t.Handled,
		Source:       t.Source,
		ParentID:     t.ParentID,
	}
}

func viewApproval(a client.Approval) approval {
	return approval{
		ID:           a.ID,
		TaskID:       a.TaskID,
		AttemptID:    a.AttemptID,
		Step:         a.Step,
		Hash:         a.Hash,
		Subject:      a.Subject,
		State:        string(a.State),
		Expires:      a.Expires,
		Revisions:    a.Revisions,
		MaxRevisions: a.MaxRevisions,
		Feedback:     a.Feedback,
		Verdict:      a.Verdict,
		Findings:     a.Findings,
		Risk:         a.Risk,
	}
}

func viewTasks(tasks []client.Task) []task {
	superseded := client.Superseded(tasks)
	out := make([]task, len(tasks))
	for i, t := range tasks {
		out[i] = viewTask(t)
		out[i].Superseded = superseded[t.ID]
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
