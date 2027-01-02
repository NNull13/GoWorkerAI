package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
)

// Reconcile atomically records a recovery decision and, for retry, admits its replacement.
func (s *Store) Reconcile(ctx context.Context, id, action string, fields map[string]string) (tasks.Task, error) {
	taskNum, err := parseID(taskPrefix, id)
	if err != nil {
		return tasks.Task{}, err
	}
	var replacement tasks.Task
	err = s.write(ctx, func(tx *sql.Tx) error {
		task, err := getTask(ctx, tx, taskNum)
		if err != nil {
			return err
		}
		if task.Status != tasks.Interrupted {
			return fmt.Errorf("%w: task %s is not interrupted", storage.ErrConflict, id)
		}
		var reconciledAt sql.NullInt64
		if err := tx.QueryRowContext(ctx, `SELECT reconciled_at FROM tasks WHERE id = ?`, taskNum).Scan(&reconciledAt); err != nil {
			return err
		}
		if reconciledAt.Valid {
			return fmt.Errorf("%w: task %s is already reconciled", storage.ErrConflict, id)
		}
		if fields == nil {
			fields = map[string]string{}
		}
		now := s.nowMillis()
		switch action {
		case "discard", "keep":
		case "retry":
			replacement, err = scanTask(tx.QueryRowContext(ctx, `INSERT INTO tasks
				(revision_id, workflow, project, inputs, signature, source, parent_task_id, base_task_id, acceptance, created_at)
				SELECT revision_id, workflow, project, inputs, signature, 'recovery', id, base_task_id, acceptance, ? FROM tasks WHERE id = ?
				RETURNING `+taskReturning, now, taskNum))
			if err != nil {
				return err
			}
			if err := recordFields(ctx, tx, replacement.Seq, 0, replacement.Step, tasks.EventKind(tasks.Queued), map[string]string{"source": "recovery/" + id}, now); err != nil {
				return err
			}
			fields["task_id"] = replacement.ID
		default:
			return fmt.Errorf("%w: unknown recovery action", storage.ErrConflict)
		}
		if _, err := tx.ExecContext(ctx, "UPDATE tasks SET reconciled_at = ? WHERE id = ?", now, taskNum); err != nil {
			return err
		}
		if err := recordFields(ctx, tx, taskNum, 0, task.Step, tasks.EventKind("recovery_"+map[string]string{"discard": "discarded", "keep": "kept", "retry": "retried"}[action]), fields, now); err != nil {
			return err
		}
		if err := recordFields(ctx, tx, taskNum, 0, task.Step, "reconciled", map[string]string{"action": action}, now); err != nil {
			return err
		}
		if !task.HandledAt.IsZero() {
			return nil
		}
		// The decision is what the task waited for: it leaves the inbox.
		return markHandled(ctx, tx, taskNum, task.Step, "recovered with "+action, now)
	})
	return replacement, err
}

// Only explicitly task-only interruptions release their project. Older records
// and interruptions with no hold field retain the existing dispatch protection.
const taskOnlyInterruption = `EXISTS (
	SELECT 1 FROM events e WHERE e.task_id = held.id AND e.kind = 'interrupted'
	AND json_extract(e.data, '$.hold') = '` + string(storage.HoldTask) + `')`

// ResumeRecovery guards dispatch against unresolved hub-wide interruptions
// in the same transaction. Project holds remain in place.
func (s *Store) ResumeRecovery(ctx context.Context, force bool) error {
	return s.write(ctx, func(tx *sql.Tx) error {
		var taskNum int64
		err := tx.QueryRowContext(ctx, `SELECT t.id FROM tasks t INDEXED BY tasks_unreconciled
			WHERE t.status = 'interrupted' AND t.reconciled_at IS NULL
			AND NOT EXISTS (SELECT 1 FROM events e WHERE e.task_id = t.id AND e.kind = ? AND json_extract(e.data, '$.hold') IN (?, ?))
			ORDER BY t.id LIMIT 1`, tasks.EventKind(tasks.Interrupted), storage.HoldProject, storage.HoldTask).Scan(&taskNum)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if err == nil && !force {
			id := formatID(taskPrefix, taskNum)
			return fmt.Errorf("%w: task %s requires recovery: goworker recover discard %s, goworker recover keep %s, or goworker recover retry %s", storage.ErrConflict, id, id, id, id)
		}
		now := s.nowMillis()
		if force {
			if err := record(ctx, tx, 0, 0, 0, "resume_forced", nil, now); err != nil {
				return err
			}
		}
		result, err := tx.ExecContext(ctx, "UPDATE hub_state SET paused = 0, updated_at = ? WHERE paused = 1", now)
		if err != nil {
			return err
		}
		changed, err := result.RowsAffected()
		if err != nil {
			return err
		}
		if changed != 0 {
			return record(ctx, tx, 0, 0, 0, tasks.HubResumed, nil, now)
		}
		return nil
	})
}
