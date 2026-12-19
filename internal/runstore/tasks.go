package runstore

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/google/uuid"
)

const taskColumns = "id, seq, revision, workflow, project, inputs, status, step, COALESCE(attempt_id, ''), reason"

func (s *Store) Existing(ctx context.Context, key, signature string) (Task, error) {
	return existing(ctx, s.db, key, signature)
}

func existing(ctx context.Context, db taskQueryer, key, signature string) (Task, error) {
	if key == "" {
		return Task{}, ErrNotFound
	}
	var gotSignature string
	task, err := scanTask(db.QueryRowContext(ctx, "SELECT "+taskColumns+", signature FROM tasks WHERE request_key = ?", key), &gotSignature)
	if err != nil {
		return Task{}, err
	}
	if signature != gotSignature {
		return Task{}, fmt.Errorf("%w: idempotency key already belongs to a different request", ErrConflict)
	}
	task.Deduplicated = true
	return task, nil
}

// Submit deduplicates before checking the active revision and queues a new request atomically.
func (s *Store) Submit(ctx context.Context, revision string, request Request) (Task, error) {
	var task Task
	err := s.write(ctx, func(tx *sql.Tx) error {
		var err error
		task, err = existing(ctx, tx, request.Key, request.Signature)
		if !errors.Is(err, ErrNotFound) {
			return err
		}
		var active sql.NullString
		if err := tx.QueryRowContext(ctx, "SELECT revision FROM hub").Scan(&active); err != nil {
			return err
		}
		if !active.Valid {
			return fmt.Errorf("%w: no active configuration", ErrNotFound)
		}
		if active.String != revision {
			return fmt.Errorf("%w: active revision changed", ErrConflict)
		}
		inputs := request.Inputs
		if len(inputs) == 0 {
			inputs = json.RawMessage("{}")
		}
		task, err = scanTask(tx.QueryRowContext(ctx, `INSERT INTO tasks
			(revision, workflow, project, inputs, request_key, signature)
			VALUES (?, ?, ?, ?, NULLIF(?, ''), ?)
			RETURNING `+taskColumns, revision, request.Workflow, request.Project, inputs, request.Key, request.Signature))
		if err != nil {
			return err
		}
		return record(ctx, tx, task, Queued, nil)
	})
	if err != nil {
		return Task{}, err
	}
	return task, nil
}

func (s *Store) Get(ctx context.Context, id string) (Task, error) {
	return getTask(ctx, s.db, id)
}

func getTask(ctx context.Context, db taskQueryer, id string) (Task, error) {
	return scanTask(db.QueryRowContext(ctx, "SELECT "+taskColumns+" FROM tasks WHERE id = ?", id))
}

func scanTask(row scanner, extra ...any) (Task, error) {
	var task Task
	fields := []any{&task.ID, &task.Seq, &task.Revision, &task.Workflow, &task.Project,
		&task.Inputs, &task.Status, &task.Step, &task.AttemptID, &task.Reason}
	err := row.Scan(append(fields, extra...)...)
	return task, findError(err)
}

func (s *Store) List(ctx context.Context) ([]Task, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT "+taskColumns+" FROM tasks ORDER BY seq")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	tasks := []Task{}
	for rows.Next() {
		task, err := scanTask(rows)
		if err != nil {
			return nil, err
		}
		tasks = append(tasks, task)
	}
	return tasks, rows.Err()
}

// Claim opens an attempt for ready work or the oldest queued task if the slot is free.
func (s *Store) Claim(ctx context.Context) (Task, error) {
	var task Task
	err := s.write(ctx, func(tx *sql.Tx) error {
		var paused bool
		if err := tx.QueryRowContext(ctx, "SELECT paused FROM hub").Scan(&paused); err != nil {
			return err
		}
		if paused {
			return ErrPaused
		}
		var err error
		task, err = scanTask(tx.QueryRowContext(ctx, `SELECT `+taskColumns+` FROM tasks
			WHERE status = 'ready' OR (status = 'queued' AND NOT EXISTS (
				SELECT 1 FROM tasks WHERE status IN ('running', 'cancelling', 'awaiting_approval', 'ready')
			)) ORDER BY seq LIMIT 1`))
		if err != nil {
			return err
		}
		attempt, err := uuid.NewRandom()
		if err != nil {
			return err
		}
		task.AttemptID = attempt.String()
		if _, err := tx.ExecContext(ctx, `INSERT INTO attempts (id, task_id, first_step, opened_at)
			VALUES (?, ?, ?, ?)`, task.AttemptID, task.ID, task.Step, timestamp()); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "UPDATE tasks SET status = 'running', attempt_id = ? WHERE id = ?", task.AttemptID, task.ID); err != nil {
			return err
		}
		task.Status = Running
		return recordFields(ctx, tx, task, Running, map[string]string{"attempt_id": task.AttemptID})
	})
	if err != nil {
		return Task{}, err
	}
	return task, nil
}

func ownedTask(ctx context.Context, tx *sql.Tx, id, attempt string) (Task, error) {
	task, err := getTask(ctx, tx, id)
	if err != nil {
		return Task{}, err
	}
	if attempt == "" || task.AttemptID != attempt {
		return Task{}, fmt.Errorf("%w: attempt does not own task %s", ErrConflict, id)
	}
	return task, nil
}

// Advance records evidence for the current step under the owning attempt.
func (s *Store) Advance(ctx context.Context, id, attempt string, evidence json.RawMessage) error {
	return s.write(ctx, func(tx *sql.Tx) error {
		task, err := ownedTask(ctx, tx, id, attempt)
		if err != nil {
			return err
		}
		if task.Status == Cancelling {
			return ErrCancelRequested
		}
		if !json.Valid(evidence) {
			return errors.New("step evidence must be valid JSON")
		}
		if _, err := tx.ExecContext(ctx, "UPDATE tasks SET step = step + 1 WHERE id = ?", id); err != nil {
			return err
		}
		return record(ctx, tx, task, "step_completed", evidence)
	})
}

// Finish closes an attempt after the caller reconciles the process and workspace.
func (s *Store) Finish(ctx context.Context, id, attempt, status, reason string) error {
	switch status {
	case Succeeded, Failed, Cancelled, Interrupted:
	default:
		return fmt.Errorf("%w: %s is not terminal", ErrConflict, status)
	}
	return s.write(ctx, func(tx *sql.Tx) error {
		task, err := ownedTask(ctx, tx, id, attempt)
		if err != nil {
			return err
		}
		if task.Status == Cancelling && status != Interrupted && status != Cancelled {
			status, reason = Cancelled, "cancel_requested"
		}
		return finish(ctx, tx, task, status, reason)
	})
}

func finish(ctx context.Context, tx *sql.Tx, task Task, status, reason string) error {
	if task.AttemptID != "" {
		if err := closeAttempt(ctx, tx, task, status); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, "UPDATE tasks SET status = ?, reason = ?, attempt_id = NULL WHERE id = ?", status, reason, task.ID); err != nil {
		return err
	}
	if status == Interrupted {
		if _, err := tx.ExecContext(ctx, "UPDATE hub SET paused = 1"); err != nil {
			return err
		}
	}
	fields := map[string]string{"reason": reason}
	if task.AttemptID != "" {
		fields["attempt_id"] = task.AttemptID
	}
	return recordFields(ctx, tx, task, status, fields)
}

func closeAttempt(ctx context.Context, tx *sql.Tx, task Task, outcome string) error {
	result, err := tx.ExecContext(ctx, "UPDATE attempts SET closed_at = ?, outcome = ? WHERE id = ? AND closed_at IS NULL",
		timestamp(), outcome, task.AttemptID)
	if err != nil {
		return err
	}
	return requireChange(result)
}

func requireChange(result sql.Result) error {
	count, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if count != 1 {
		return ErrConflict
	}
	return nil
}

func (s *Store) Cancel(ctx context.Context, id string) error {
	return s.write(ctx, func(tx *sql.Tx) error {
		task, err := getTask(ctx, tx, id)
		if err != nil {
			return err
		}
		switch task.Status {
		case Queued, Ready:
			return finish(ctx, tx, task, Cancelled, "cancel_requested")
		case AwaitingApproval:
			approval, err := pendingApproval(ctx, tx, id)
			if err != nil {
				return err
			}
			return endApproval(ctx, tx, task, approval, Cancelled, Cancelled, "cancel_requested")
		case Running:
			if _, err := tx.ExecContext(ctx, "UPDATE tasks SET status = 'cancelling' WHERE id = ?", id); err != nil {
				return err
			}
			return recordFields(ctx, tx, task, Cancelling, map[string]string{"attempt_id": task.AttemptID})
		default:
			return fmt.Errorf("%w: cannot cancel task %s in state %s", ErrConflict, id, task.Status)
		}
	})
}

// Recover interrupts an orphaned attempt and durably pauses dispatch.
// Call it only after taking the daemon lock.
func (s *Store) Recover(ctx context.Context) error {
	return s.write(ctx, func(tx *sql.Tx) error {
		task, err := scanTask(tx.QueryRowContext(ctx, `SELECT `+taskColumns+` FROM tasks
			WHERE status IN ('running', 'cancelling')`))
		if errors.Is(err, ErrNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		return finish(ctx, tx, task, Interrupted, "orphaned_attempt")
	})
}

// Resume lifts the dispatch pause after the operator has reconciled the process and workspace.
func (s *Store) Resume(ctx context.Context) error {
	return s.write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "UPDATE hub SET paused = 0")
		return err
	})
}
