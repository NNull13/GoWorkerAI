package hub

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
)

// MaxStartReasonBytes bounds why a person rejects the start of a task.
const MaxStartReasonBytes = 2000

// SetStartApproval turns the start approval on or off. While it is on, a new
// task of an agent, a trigger or a token waits until a person approves it; one
// that a person creates starts at once. Turning it off starts no task that
// already waits.
func (h *Hub) SetStartApproval(ctx context.Context, on bool) error {
	return h.db.SetStartApproval(ctx, on)
}

// DecideStart answers, for a person, a task that waits for the approval of its
// start: it is queued, or it ends as rejected and its coordinator reads reason.
func (h *Hub) DecideStart(ctx context.Context, id string, decision tasks.Decision, reason string) (tasks.Task, error) {
	reason = strings.TrimSpace(reason)
	if len(reason) > MaxStartReasonBytes {
		return tasks.Task{}, &Error{Kind: InputInvalid, Err: fmt.Errorf("reason is longer than %d bytes", MaxStartReasonBytes)}
	}
	var err error
	switch decision {
	case tasks.Approve:
		err = h.db.ApproveStart(ctx, id)
	case tasks.Reject:
		if reason == "" {
			reason = "a person did not approve its start"
		}
		err = h.db.RejectStart(ctx, id, reason)
	default:
		err = &Error{Kind: InputInvalid, Err: errors.New("the start of a task can only be approved or rejected")}
	}
	if err != nil {
		return tasks.Task{}, err
	}
	h.notify.signal()
	return h.db.Get(ctx, id)
}
