package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/NNull13/GoWorkerAI/internal/storage"
	"github.com/NNull13/GoWorkerAI/internal/tasks"
)

// Reconcile atomically records a recovery decision and, for retry, admits its replacement.
func (s *Store) Reconcile(ctx context.Context, id, action string, fields map[string]string) (tasks.Task, error) {
	var replacement tasks.Task
	err := s.write(ctx, func(tx *sql.Tx) error {
		task, err := getTask(ctx, tx, id)
		if err != nil {
			return err
		}
		if task.Status != tasks.Interrupted {
			return fmt.Errorf("%w: task %s is not interrupted", storage.ErrConflict, id)
		}
		var exists bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM events WHERE task_id = ? AND kind = 'reconciled')`, id).Scan(&exists); err != nil {
			return err
		}
		if exists {
			return fmt.Errorf("%w: task %s is already reconciled", storage.ErrConflict, id)
		}
		if fields == nil {
			fields = map[string]string{}
		}
		switch action {
		case "discard", "keep":
		case "retry":
			replacement, err = scanTask(tx.QueryRowContext(ctx, `INSERT INTO tasks (revision, workflow, project, inputs, signature) VALUES (?, ?, ?, ?, '') RETURNING `+taskColumns, task.Revision, task.Workflow, task.Project, task.Inputs))
			if err != nil {
				return err
			}
			if err := recordFields(ctx, tx, replacement, tasks.EventKind(tasks.Queued), map[string]string{"source": "recovery/" + id}); err != nil {
				return err
			}
			fields["task_id"] = replacement.ID
		default:
			return fmt.Errorf("%w: unknown recovery action", storage.ErrConflict)
		}
		if err := recordFields(ctx, tx, task, tasks.EventKind("recovery_"+map[string]string{"discard": "discarded", "keep": "kept", "retry": "retried"}[action]), fields); err != nil {
			return err
		}
		return recordFields(ctx, tx, task, tasks.EventKind("reconciled"), map[string]string{"action": action})
	})
	return replacement, err
}

// ResumeRecovery guards dispatch against unresolved interruptions in the same transaction.
func (s *Store) ResumeRecovery(ctx context.Context, force bool) error {
	return s.write(ctx, func(tx *sql.Tx) error {
		var id string
		err := tx.QueryRowContext(ctx, `SELECT id FROM tasks WHERE status = 'interrupted' AND NOT EXISTS (SELECT 1 FROM events WHERE task_id = tasks.id AND kind = 'reconciled') ORDER BY seq LIMIT 1`).Scan(&id)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if id != "" && !force {
			return fmt.Errorf("%w: task %s requires recovery: goworker recover discard %s, goworker recover keep %s, or goworker recover retry %s", storage.ErrConflict, id, id, id, id)
		}
		if force {
			if err := record(ctx, tx, tasks.Task{}, tasks.EventKind("resume_forced"), nil); err != nil {
				return err
			}
		}
		result, err := tx.ExecContext(ctx, "UPDATE hub SET paused = 0 WHERE paused = 1")
		if err != nil {
			return err
		}
		changed, err := result.RowsAffected()
		if err != nil {
			return err
		}
		if changed != 0 {
			return record(ctx, tx, tasks.Task{}, tasks.HubResumed, nil)
		}
		return nil
	})
}
