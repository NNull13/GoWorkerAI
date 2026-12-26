package intake

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/NNull13/GoWorkerAI/v2/internal/hub/fault"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
)

// MaxStartReasonBytes bounds why a person rejects the start of a task.
const MaxStartReasonBytes = 2000

// SetStartApproval turns the start approval on or off. While it is on, a new
// task of an agent, a workflow step, a trigger or a token waits until a person approves it; one
// that a person creates starts at once. Turning it off starts no task that
// already waits.
func (h *Intake) SetStartApproval(ctx context.Context, on bool) error {
	return h.Store.SetStartApproval(ctx, on)
}

// DecideStart answers, for a person, a task that waits for the approval of its
// start: it is queued, or it ends as rejected and its coordinator reads reason.
func (h *Intake) DecideStart(ctx context.Context, id string, decision tasks.Decision, reason string) (tasks.Task, error) {
	reason = strings.TrimSpace(reason)
	if len(reason) > MaxStartReasonBytes {
		return tasks.Task{}, &fault.Error{Kind: fault.InputInvalid, Err: fmt.Errorf("reason is longer than %d bytes", MaxStartReasonBytes)}
	}
	var err error
	switch decision {
	case tasks.Approve:
		err = h.Store.ApproveStart(ctx, id)
	case tasks.Reject:
		if reason == "" {
			reason = "a person did not approve its start"
		}
		err = h.Store.RejectStart(ctx, id, reason)
	default:
		err = &fault.Error{Kind: fault.InputInvalid, Err: errors.New("the start of a task can only be approved or rejected")}
	}
	if err != nil {
		return tasks.Task{}, err
	}
	h.Notify.Signal()
	return h.Store.Get(ctx, id)
}
