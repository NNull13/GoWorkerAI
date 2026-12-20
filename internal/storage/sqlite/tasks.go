package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/NNull13/GoWorkerAI/internal/storage"
	"github.com/NNull13/GoWorkerAI/internal/tasks"
	"github.com/google/uuid"
)

const taskColumns = "id, seq, revision, workflow, project, inputs, status, step, COALESCE(attempt_id, ''), reason, delivered_branch, delivered_commit, COALESCE(resume_at, 0), COALESCE(session_id, '')"

// Existing returns a previously admitted task matching key and signature.
// It returns storage.ErrConflict if key belongs to a different request.
func (s *Store) Existing(ctx context.Context, key, signature string) (tasks.Task, error) {
	return existing(ctx, s.readDB, key, signature)
}

func existing(ctx context.Context, db taskQueryer, key, signature string) (tasks.Task, error) {
	if key == "" {
		return tasks.Task{}, storage.ErrNotFound
	}
	var gotSignature string
	task, err := scanTask(db.QueryRowContext(ctx, "SELECT "+taskColumns+", signature FROM tasks WHERE request_key = ?", key), &gotSignature)
	if err != nil {
		return tasks.Task{}, err
	}
	if signature != gotSignature {
		return tasks.Task{}, fmt.Errorf("%w: idempotency key already belongs to a different request", storage.ErrConflict)
	}
	task.Deduplicated = true
	return task, nil
}

// Submit deduplicates before checking the active revision and queues a new request atomically.
func (s *Store) Submit(ctx context.Context, revision string, request storage.Request) (tasks.Task, error) {
	if len(request.Inputs) > 128<<10 {
		return tasks.Task{}, errors.New("task inputs exceed 128 KiB")
	}
	var task tasks.Task
	err := s.writeIf(ctx, func(tx *sql.Tx) (bool, error) {
		var err error
		task, err = existing(ctx, tx, request.Key, request.Signature)
		if err == nil {
			return false, nil
		}
		if !errors.Is(err, storage.ErrNotFound) {
			return false, err
		}
		var active sql.NullString
		if err := tx.QueryRowContext(ctx, "SELECT revision FROM hub").Scan(&active); err != nil {
			return false, err
		}
		if !active.Valid {
			return false, fmt.Errorf("%w: no active configuration", storage.ErrNotFound)
		}
		if active.String != revision {
			return false, fmt.Errorf("%w: active revision changed", storage.ErrConflict)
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
			return false, err
		}
		return true, record(ctx, tx, task, tasks.EventKind(tasks.Queued), nil)
	})
	if err != nil {
		return tasks.Task{}, err
	}
	return task, nil
}

// Get returns a task by ID.
func (s *Store) Get(ctx context.Context, id string) (tasks.Task, error) {
	return getTask(ctx, s.readDB, id)
}

func getTask(ctx context.Context, db taskQueryer, id string) (tasks.Task, error) {
	return scanTask(db.QueryRowContext(ctx, "SELECT "+taskColumns+" FROM tasks WHERE id = ?", id))
}

func scanTask(row scanner, extra ...any) (tasks.Task, error) {
	var task tasks.Task
	var branch, commit sql.NullString
	var resumeAt int64
	fields := []any{&task.ID, &task.Seq, &task.Revision, &task.Workflow, &task.Project,
		&task.Inputs, &task.Status, &task.Step, &task.AttemptID, &task.Reason, &branch, &commit, &resumeAt, &task.SessionID}
	err := row.Scan(append(fields, extra...)...)
	if resumeAt != 0 {
		task.ResumeAt = time.Unix(0, resumeAt).UTC()
	}
	if branch.Valid && commit.Valid {
		task.Delivery = &tasks.Delivery{Branch: branch.String, Commit: commit.String}
	}
	return task, findError(err)
}

// List returns all tasks ordered by FIFO sequence number.
func (s *Store) List(ctx context.Context) ([]tasks.Task, error) {
	rows, err := s.readDB.QueryContext(ctx, "SELECT "+taskColumns+" FROM tasks ORDER BY seq")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	tasks := []tasks.Task{}
	for rows.Next() {
		task, err := scanTask(rows)
		if err != nil {
			return nil, err
		}
		tasks = append(tasks, task)
	}
	return tasks, rows.Err()
}

// Claim opens an attempt for the next task if the execution slot is free: ready
// work first, then the oldest queued task whose project has no unfinished work.
func (s *Store) Claim(ctx context.Context) (tasks.Task, error) {
	var task tasks.Task
	err := s.write(ctx, func(tx *sql.Tx) error {
		var paused bool
		if err := tx.QueryRowContext(ctx, "SELECT paused FROM hub").Scan(&paused); err != nil {
			return err
		}
		if paused {
			return storage.ErrPaused
		}
		var err error
		// One task runs at a time. Ready work goes first because it is older.
		// A queued task waits while its project has other unfinished work.
		task, err = scanTask(tx.QueryRowContext(ctx, `SELECT `+taskColumns+` FROM tasks candidate
			WHERE NOT EXISTS (SELECT 1 FROM tasks WHERE status IN ('running', 'cancelling'))
			AND (status = 'ready' OR (status = 'queued' AND NOT EXISTS (
				SELECT 1 FROM tasks unfinished WHERE unfinished.project = candidate.project
				AND unfinished.status IN ('running', 'cancelling', 'awaiting_approval', 'ready', 'paused_quota')
			))) ORDER BY status = 'ready' DESC, seq LIMIT 1`))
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
		// The session belongs to this attempt only; a later step must not inherit it.
		if _, err := tx.ExecContext(ctx, "UPDATE tasks SET status = 'running', attempt_id = ?, session_id = NULL, resume_at = NULL WHERE id = ?", task.AttemptID, task.ID); err != nil {
			return err
		}
		task.Status = tasks.Running
		return recordFields(ctx, tx, task, tasks.EventKind(tasks.Running), map[string]string{"attempt_id": task.AttemptID})
	})
	if err != nil {
		return tasks.Task{}, err
	}
	return task, nil
}

func ownedTask(ctx context.Context, tx *sql.Tx, id, attempt string) (tasks.Task, error) {
	task, err := getTask(ctx, tx, id)
	if err != nil {
		return tasks.Task{}, err
	}
	if attempt == "" || task.AttemptID != attempt {
		return tasks.Task{}, fmt.Errorf("%w: attempt does not own task %s", storage.ErrConflict, id)
	}
	return task, nil
}

// Advance records evidence for the current step under the owning attempt.
func (s *Store) Advance(ctx context.Context, id, attempt string, evidence json.RawMessage) error {
	if len(evidence) > 64<<10 {
		return errors.New("step evidence exceeds 64 KiB")
	}
	return s.write(ctx, func(tx *sql.Tx) error {
		task, err := ownedTask(ctx, tx, id, attempt)
		if err != nil {
			return err
		}
		if task.Status == tasks.Cancelling {
			return storage.ErrCancelRequested
		}
		if !json.Valid(evidence) {
			return errors.New("step evidence must be valid JSON")
		}
		if _, err := tx.ExecContext(ctx, "UPDATE tasks SET step = step + 1 WHERE id = ?", id); err != nil {
			return err
		}
		return record(ctx, tx, task, tasks.StepCompleted, evidence)
	})
}

// Finish closes an attempt after the caller reconciles the process and workspace.
func (s *Store) Finish(ctx context.Context, id, attempt string, status tasks.Status, reason string, delivery tasks.Delivery) error {
	if !status.Terminal() {
		return fmt.Errorf("%w: %s is not terminal", storage.ErrConflict, status)
	}
	return s.write(ctx, func(tx *sql.Tx) error {
		task, err := ownedTask(ctx, tx, id, attempt)
		if err != nil {
			return err
		}
		if task.Status == tasks.Cancelling && status != tasks.Interrupted && status != tasks.Cancelled {
			status, reason = tasks.Cancelled, "cancel_requested"
		}
		return finish(ctx, tx, task, status, reason, delivery)
	})
}

func finish(ctx context.Context, tx *sql.Tx, task tasks.Task, status tasks.Status, reason string, delivery tasks.Delivery) error {
	if task.AttemptID != "" {
		if err := closeAttempt(ctx, tx, task, status); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `UPDATE tasks
		SET status = ?, reason = ?, attempt_id = NULL, resume_at = NULL, session_id = NULL, delivered_branch = NULLIF(?, ''), delivered_commit = NULLIF(?, '')
		WHERE id = ?`, status, reason, delivery.Branch, delivery.Commit, task.ID); err != nil {
		return err
	}
	if status == tasks.Interrupted {
		if _, err := tx.ExecContext(ctx, "UPDATE hub SET paused = 1"); err != nil {
			return err
		}
		if err := record(ctx, tx, tasks.Task{}, tasks.HubPaused, nil); err != nil {
			return err
		}
	}
	fields := map[string]string{"reason": reason}
	if task.AttemptID != "" {
		fields["attempt_id"] = task.AttemptID
	}
	return recordFields(ctx, tx, task, tasks.EventKind(status), fields)
}

func closeAttempt(ctx context.Context, tx *sql.Tx, task tasks.Task, outcome tasks.Status) error {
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
		return storage.ErrConflict
	}
	return nil
}

// Cancel terminates a waiting task immediately or marks a running task as cancelling.
func (s *Store) Cancel(ctx context.Context, id string) error {
	return s.write(ctx, func(tx *sql.Tx) error {
		task, err := getTask(ctx, tx, id)
		if err != nil {
			return err
		}
		switch task.Status {
		case tasks.Queued, tasks.Ready, tasks.PausedQuota:
			return finish(ctx, tx, task, tasks.Cancelled, "cancel_requested", tasks.Delivery{})
		case tasks.AwaitingApproval:
			approval, err := pendingApproval(ctx, tx, id)
			if err != nil {
				return err
			}
			return endApproval(ctx, tx, task, approval, tasks.ApprovalCancelledState, tasks.Cancelled, "cancel_requested")
		case tasks.Running:
			if _, err := tx.ExecContext(ctx, "UPDATE tasks SET status = 'cancelling' WHERE id = ?", id); err != nil {
				return err
			}
			return recordFields(ctx, tx, task, tasks.EventKind(tasks.Cancelling), map[string]string{"attempt_id": task.AttemptID})
		default:
			return fmt.Errorf("%w: cannot cancel task %s in state %s", storage.ErrConflict, id, task.Status)
		}
	})
}

// Recover interrupts an orphaned attempt and durably pauses dispatch.
// Call it only after taking the daemon lock.
func (s *Store) Recover(ctx context.Context) error {
	return s.writeIf(ctx, func(tx *sql.Tx) (bool, error) {
		rows, err := tx.QueryContext(ctx, `SELECT `+taskColumns+` FROM tasks WHERE status IN ('running', 'cancelling')`)
		if err != nil {
			return false, err
		}
		var found []tasks.Task
		for rows.Next() {
			task, err := scanTask(rows)
			if err != nil {
				rows.Close()
				return false, err
			}
			found = append(found, task)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return false, err
		}
		rows.Close()
		for _, task := range found {
			if err := finish(ctx, tx, task, tasks.Interrupted, "orphaned_attempt", tasks.Delivery{}); err != nil {
				return false, err
			}
		}
		return len(found) > 0, nil
	})
}

// Resume lifts the dispatch pause after the operator has reconciled the process and workspace.
func (s *Store) Resume(ctx context.Context) error {
	return s.writeIf(ctx, func(tx *sql.Tx) (bool, error) {
		result, err := tx.ExecContext(ctx, "UPDATE hub SET paused = 0 WHERE paused = 1")
		if err != nil {
			return false, err
		}
		changed, err := result.RowsAffected()
		if err != nil || changed == 0 {
			return false, err
		}
		return true, record(ctx, tx, tasks.Task{}, tasks.HubResumed, nil)
	})
}

// TaskStatuses returns task IDs and states without loading task inputs.
func (s *Store) TaskStatuses(ctx context.Context) (map[string]tasks.Status, error) {
	rows, err := s.readDB.QueryContext(ctx, "SELECT id, status FROM tasks")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := make(map[string]tasks.Status)
	for rows.Next() {
		var id string
		var status tasks.Status
		if err := rows.Scan(&id, &status); err != nil {
			return nil, err
		}
		result[id] = status
	}
	return result, rows.Err()
}
