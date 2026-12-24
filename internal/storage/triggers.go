package storage

import (
	"errors"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
)

// ErrTriggerLimit reports that admitting a new task would exceed a trigger limit.
var ErrTriggerLimit = errors.New("trigger rate limit reached")

// TriggerLimitError names the admission limit that deferred a trigger item:
// max_per_hour, max_per_day, or max_open. It matches ErrTriggerLimit.
type TriggerLimitError struct{ Limit string }

func (e *TriggerLimitError) Error() string { return ErrTriggerLimit.Error() + ": " + e.Limit }

// Is reports whether target is ErrTriggerLimit.
func (*TriggerLimitError) Is(target error) bool { return target == ErrTriggerLimit }

// ErrTriggerPaused reports that the trigger is paused.
var ErrTriggerPaused = errors.New("trigger is paused")

// TriggerAdmission carries limits and audit data into the task transaction.
type TriggerAdmission struct {
	ID, Item, Title                string
	MaxPerHour, MaxPerDay, MaxOpen int
	// Reason says why it starts when its source did not, such as "by_hand".
	Reason string
}

// TriggerState stores the acknowledged schedule cursor and any pending slot.
// Deferred names the admission limit holding back the pending slot; it is
// empty when the slot is not deferred.
type TriggerState struct {
	ID, Cursor, Pending, Deferred, LastError string
	NextPollAt, LastPolledAt                 *time.Time
	Paused                                   bool
	Failures                                 int
}

// TriggerEvent is a hub audit event about a source item. A refused admission
// has a stable Reason code with its Detail and rail Facts. Title lets a person
// recognize the item, such as the subject of a mail; it comes from outside.
type TriggerEvent struct {
	Kind   tasks.EventKind
	ID     string
	Item   string
	Title  string
	Reason string
	Detail string
	Facts  []string
}

// FinishedFilter chooses the tasks that a trigger waits for.
type FinishedFilter struct {
	Workflow, Project string
	Statuses          []tasks.Status
}

// FinishedTask is a task that ended and when.
type FinishedTask struct {
	Task tasks.Task
	At   time.Time
}
