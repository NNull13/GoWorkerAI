package workflows

import (
	"encoding/json"
	"fmt"
	"slices"
	"time"
)

// Mailbox event kinds that a child task's transition writes on its parent.
const (
	MailboxChildFinished     = "child_finished"
	MailboxChildFailed       = "child_failed"
	MailboxOutOfScope        = "out_of_scope"
	MailboxApprovalRequested = "approval_requested"
	MailboxApprovalDecided   = "approval_decided"
)

// MailboxKinds lists every mailbox kind a wake can listen to.
var MailboxKinds = []string{MailboxChildFinished, MailboxChildFailed, MailboxOutOfScope, MailboxApprovalRequested, MailboxApprovalDecided}

// DefaultWakeOn is the set of mailbox kinds that wake a coordinator when the
// step does not list them.
var DefaultWakeOn = []string{MailboxChildFinished, MailboxChildFailed, MailboxOutOfScope, MailboxApprovalDecided}

// Wake defaults and bounds.
const (
	DefaultWakeBatch = 2 * time.Minute
	DefaultMaxWakes  = 12
	MaxWakes         = 50
)

// The next field of a wake step's handoff and its values.
const (
	WakeNextField = "next"
	WakeNextWait  = "wait"
	WakeNextDone  = "done"
	// WakeNotesField is the optional handoff field the hub keeps as the
	// coordinator's memory between wakes.
	WakeNotesField = "notes"
)

// Wake makes an agent step a coordinator that runs in turns. A handoff with
// next "wait" parks the task until its children report; "done" advances it.
type Wake struct {
	// On lists the mailbox kinds that wake the coordinator. Other kinds are
	// still delivered with the next wake.
	On []string
	// Batch is how long the oldest waking event waits for others to join it.
	// A child failure wakes the coordinator without waiting.
	Batch time.Duration
	// MaxWakes bounds the wakes of one task step.
	MaxWakes int
}

// Wakes reports whether kind wakes the coordinator.
func (w Wake) Wakes(kind string) bool { return slices.Contains(w.On, kind) }

// WakeNext returns the next value of a validated wake step handoff.
func WakeNext(handoff string) (string, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal([]byte(handoff), &fields); err != nil {
		return "", fmt.Errorf("wake handoff: %w", err)
	}
	var next string
	if err := json.Unmarshal(fields[WakeNextField], &next); err != nil || (next != WakeNextWait && next != WakeNextDone) {
		return "", fmt.Errorf("wake handoff: %s must be %q or %q", WakeNextField, WakeNextWait, WakeNextDone)
	}
	return next, nil
}
