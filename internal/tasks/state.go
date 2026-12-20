// Package tasks defines the durable runtime records shared by the daemon
// and its run store. Record fields and JSON tags form part of the control
// socket contract.
package tasks

import (
	"encoding/json"
	"time"
)

// Status is the durable state of a task.
type Status string

// Task statuses persisted by the run store.
const (
	Queued           Status = "queued"
	Running          Status = "running"
	Cancelling       Status = "cancelling"
	AwaitingApproval Status = "awaiting_approval"
	Ready            Status = "ready"
	Succeeded        Status = "succeeded"
	Failed           Status = "failed"
	Cancelled        Status = "cancelled"
	Interrupted      Status = "interrupted"
)

// Task is a workflow submission pinned to a configuration revision.
// Seq orders admissions. Deduplicated indicates an idempotent submission
// that returned an existing task.
type Task struct {
	ID           string          `json:"id"`
	Seq          int64           `json:"seq"`
	Revision     string          `json:"revision"`
	Workflow     string          `json:"workflow"`
	Project      string          `json:"project"`
	Inputs       json.RawMessage `json:"inputs"`
	Status       Status          `json:"status"`
	Step         int             `json:"step"`
	AttemptID    string          `json:"attempt_id,omitempty"`
	Reason       string          `json:"reason,omitempty"`
	Delivery     *Delivery       `json:"delivery,omitempty"`
	Deduplicated bool            `json:"deduplicated"`
}

// Delivery identifies the local branch created for a task and its original tip.
type Delivery struct {
	Branch string `json:"branch"`
	Commit string `json:"commit"`
}

// Approval records the subject and decision state for one task step.
// Hash identifies the exact subject that the operator reviews.
type Approval struct {
	ID        string          `json:"id"`
	TaskID    string          `json:"task_id"`
	AttemptID string          `json:"attempt_id"`
	Step      int             `json:"step"`
	Hash      string          `json:"hash"`
	Subject   json.RawMessage `json:"subject"`
	State     ApprovalState   `json:"state"`
	Expires   time.Time       `json:"expires"`
}

// Revision identifies an immutable configuration snapshot.
// Data contains the canonical JSON bytes and encodes as base64 in JSON responses.
type Revision struct {
	ID   string `json:"id"`
	Data []byte `json:"data"`
}

// Event is an audit record associated with a task and ordered by Seq.
type Event struct {
	Seq  int64           `json:"seq"`
	Kind EventKind       `json:"kind"`
	Step int             `json:"step"`
	Data json.RawMessage `json:"data"`
	At   time.Time       `json:"at"`
}

// Terminal reports whether the task has left the queue with a final outcome.
func (s Status) Terminal() bool {
	switch s {
	case Succeeded, Failed, Cancelled, Interrupted:
		return true
	default:
		return false
	}
}

// CanTransition reports whether the runtime can move between two task statuses.
func CanTransition(from, to Status) bool {
	switch from {
	case Queued, Ready:
		return to == Running || to == Cancelled
	case Running:
		return to == Cancelling || to == AwaitingApproval || to == Succeeded || to == Failed || to == Interrupted
	case Cancelling:
		return to == Cancelled || to == Interrupted
	case AwaitingApproval:
		return to == Ready || to == Failed || to == Cancelled
	default:
		return false
	}
}

// ApprovalState is the durable state of an approval.
type ApprovalState string

// Approval states persisted by the run store.
const (
	ApprovalCancelledState ApprovalState = "cancelled"
	Pending                ApprovalState = "pending"
	Approved               ApprovalState = "approved"
	Rejected               ApprovalState = "rejected"
	Expired                ApprovalState = "expired"
	Superseded             ApprovalState = "superseded"
)

// Decision is the action requested by the operator at an approval gate.
type Decision string

// Supported approval decisions.
const (
	Approve Decision = "approve"
	Reject  Decision = "reject"
)

// Subject binds the execution authority and workspace snapshot to ordered
// evidence. E is the runtime's step evidence record.
type Subject[E any] struct {
	Policy   string `json:"policy_revision"`
	Snapshot string `json:"snapshot"`
	Evidence []E    `json:"evidence"`
}

// EventKind identifies the durable audit event.
type EventKind string

// Audit events other than task status changes.
const (
	StepCompleted      EventKind = "step_completed"
	ApprovalApproved   EventKind = "approval_approved"
	ApprovalRejected   EventKind = "approval_rejected"
	ApprovalExpired    EventKind = "approval_expired"
	ApprovalCancelled  EventKind = "approval_cancelled"
	ApprovalSuperseded EventKind = "approval_superseded"
)
