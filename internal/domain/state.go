// Package domain defines the durable runtime records shared by the daemon
// and its run store. Record fields and JSON tags form part of the control
// socket contract.
package domain

import (
	"encoding/json"
	"time"
)

// Task statuses persisted by the run store.
const (
	Queued           = "queued"
	Running          = "running"
	Cancelling       = "cancelling"
	AwaitingApproval = "awaiting_approval"
	Ready            = "ready"
	Succeeded        = "succeeded"
	Failed           = "failed"
	Cancelled        = "cancelled"
	Interrupted      = "interrupted"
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
	Status       string          `json:"status"`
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
	State     string          `json:"state"`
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
	Kind string          `json:"kind"`
	Step int             `json:"step"`
	Data json.RawMessage `json:"data"`
	At   time.Time       `json:"at"`
}
