package sqlite

import (
	"context"
	"database/sql"

	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
)

// SetStartApproval stores the start approval switch with its audit event.
func (s *Store) SetStartApproval(ctx context.Context, on bool) error {
	kind := tasks.StartApprovalOff
	if on {
		kind = tasks.StartApprovalOn
	}
	return s.writeIf(ctx, func(tx *sql.Tx) (bool, error) {
		now := s.nowMillis()
		result, err := tx.ExecContext(ctx, "UPDATE hub_state SET start_approval = ?1, updated_at = ?2 WHERE start_approval <> ?1", on, now)
		if err != nil {
			return false, err
		}
		changed, err := result.RowsAffected()
		if err != nil || changed == 0 {
			return false, err
		}
		return true, record(ctx, tx, 0, 0, 0, kind, nil, now)
	})
}

// holdStart pauses a task that was just queued when the start approval is on.
func holdStart(ctx context.Context, tx *sql.Tx, task *tasks.Task, now int64) error {
	var on bool
	if err := tx.QueryRowContext(ctx, "SELECT start_approval FROM hub_state").Scan(&on); err != nil || !on {
		return err
	}
	if _, err := tx.ExecContext(ctx, "UPDATE tasks SET status = 'paused', reason = ? WHERE id = ?", tasks.PauseStartApproval, task.Seq); err != nil {
		return err
	}
	task.Status, task.Reason = tasks.Paused, tasks.PauseStartApproval
	return recordFields(ctx, tx, task.Seq, 0, task.Step, tasks.EventKind(tasks.Paused), map[string]string{"reason": tasks.PauseStartApproval}, now)
}

// ApproveStart queues a task that waits for the approval of its start.
func (s *Store) ApproveStart(ctx context.Context, id string) error {
	return s.answerStart(ctx, id, func(tx *sql.Tx, task tasks.Task) error {
		if _, err := tx.ExecContext(ctx, "UPDATE tasks SET status = 'queued', reason = '' WHERE id = ?", task.Seq); err != nil {
			return err
		}
		return recordFields(ctx, tx, task.Seq, 0, task.Step, tasks.EventKind(tasks.Queued), map[string]string{"reason": tasks.QueuedStartApproved}, s.nowMillis())
	})
}

// RejectStart ends a task that waits for the approval of its start.
func (s *Store) RejectStart(ctx context.Context, id, reason string) error {
	return s.answerStart(ctx, id, func(tx *sql.Tx, task tasks.Task) error {
		return s.finish(ctx, tx, task, 0, tasks.TaskRejected, reason, tasks.Delivery{}, storage.HoldAll)
	})
}

func (s *Store) answerStart(ctx context.Context, id string, answer func(*sql.Tx, tasks.Task) error) error {
	taskNum, err := parseID(taskPrefix, id)
	if err != nil {
		return err
	}
	return s.write(ctx, func(tx *sql.Tx) error {
		task, err := getTask(ctx, tx, taskNum)
		if err != nil {
			return err
		}
		if !task.WaitsToStart() {
			return storage.Describe(storage.ErrConflict, "task %s is %s and does not wait for the approval of its start", id, task.Status)
		}
		return answer(tx, task)
	})
}
