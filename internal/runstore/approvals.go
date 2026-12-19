package runstore

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

const approvalColumns = "id, task_id, attempt_id, step, subject_hash, subject, state, expires_at"

// PauseApproval closes the owning attempt and retains the task slot for a decision.
func (s *Store) PauseApproval(ctx context.Context, id, attempt, hash string, subject json.RawMessage, expires time.Time) error {
	if hash == "" || !json.Valid(subject) || expires.IsZero() {
		return errors.New("approval requires a hash, JSON subject, and expiry")
	}
	return s.write(ctx, func(tx *sql.Tx) error {
		task, err := ownedTask(ctx, tx, id, attempt)
		if err != nil {
			return err
		}
		if task.Status == Cancelling {
			return ErrCancelRequested
		}
		approval, err := scanApproval(tx.QueryRowContext(ctx, `INSERT INTO approvals
			(task_id, attempt_id, step, subject_hash, subject, expires_at) VALUES (?, ?, ?, ?, ?, ?)
			RETURNING `+approvalColumns, id, attempt, task.Step, hash, subject, expires.UnixNano()))
		if err != nil {
			return err
		}
		if err := closeAttempt(ctx, tx, task, AwaitingApproval); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "UPDATE tasks SET status = 'awaiting_approval', attempt_id = NULL WHERE id = ?", id); err != nil {
			return err
		}
		return recordFields(ctx, tx, task, AwaitingApproval, map[string]string{
			"approval_id": approval.ID, "subject_hash": hash, "attempt_id": attempt,
		})
	})
}

func (s *Store) Approval(ctx context.Context, id string) (Approval, error) {
	return getApproval(ctx, s.db, id)
}

// Approvals lists pending decisions in the order they were created.
func (s *Store) Approvals(ctx context.Context) ([]Approval, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT "+approvalColumns+" FROM approvals WHERE state = 'pending' ORDER BY seq")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	approvals := []Approval{}
	for rows.Next() {
		approval, err := scanApproval(rows)
		if err != nil {
			return nil, err
		}
		approvals = append(approvals, approval)
	}
	return approvals, rows.Err()
}

func getApproval(ctx context.Context, db taskQueryer, id string) (Approval, error) {
	return scanApproval(db.QueryRowContext(ctx, "SELECT "+approvalColumns+" FROM approvals WHERE id = ?", id))
}

func pendingApproval(ctx context.Context, db taskQueryer, taskID string) (Approval, error) {
	return scanApproval(db.QueryRowContext(ctx, "SELECT "+approvalColumns+" FROM approvals WHERE task_id = ? AND state = 'pending'", taskID))
}

func scanApproval(row scanner) (Approval, error) {
	var approval Approval
	var expires int64
	err := row.Scan(&approval.ID, &approval.TaskID, &approval.AttemptID, &approval.Step, &approval.Hash,
		&approval.Subject, &approval.State, &expires)
	approval.Expires = time.Unix(0, expires).UTC()
	return approval, findError(err)
}

// Decide requires the complete hash of the pending subject.
func (s *Store) Decide(ctx context.Context, id, hash string, approve bool, reason string) error {
	return s.write(ctx, func(tx *sql.Tx) error {
		approval, err := getApproval(ctx, tx, id)
		if err != nil {
			return err
		}
		if approval.State != "pending" || hash != approval.Hash || approval.Expires.UnixNano() <= timestamp() {
			return fmt.Errorf("%w: approval %s is stale or does not match its subject", ErrConflict, id)
		}
		task, err := getTask(ctx, tx, approval.TaskID)
		if err != nil {
			return err
		}
		if approve {
			return endApproval(ctx, tx, task, approval, "approved", Ready, reason)
		}
		if reason == "" {
			reason = "approval_rejected"
		}
		return endApproval(ctx, tx, task, approval, "rejected", Failed, reason)
	})
}

// Supersede invalidates an unconsumed decision and prepares the task to rebuild its gate.
func (s *Store) Supersede(ctx context.Context, id, hash string) error {
	return s.write(ctx, func(tx *sql.Tx) error {
		approval, err := getApproval(ctx, tx, id)
		if err != nil {
			return err
		}
		task, err := getTask(ctx, tx, approval.TaskID)
		if err != nil {
			return err
		}
		atPendingGate := approval.State == "pending" && task.Status == AwaitingApproval && task.Step == approval.Step
		atApprovedGate := approval.State == "approved" && task.Status == Ready && task.Step == approval.Step+1
		if hash != approval.Hash || (!atPendingGate && !atApprovedGate) {
			return fmt.Errorf("%w: approval %s cannot be superseded", ErrConflict, id)
		}
		result, err := tx.ExecContext(ctx, `UPDATE approvals SET state = 'superseded'
			WHERE id = ? AND state = ? AND subject_hash = ?`, id, approval.State, hash)
		if err != nil {
			return err
		}
		if err := requireChange(result); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "UPDATE tasks SET status = 'ready', step = ? WHERE id = ?", approval.Step, task.ID); err != nil {
			return err
		}
		task.Step = approval.Step
		return recordFields(ctx, tx, task, "approval_superseded", map[string]string{"approval_id": id})
	})
}

func (s *Store) Expire(ctx context.Context, now time.Time) error {
	return s.write(ctx, func(tx *sql.Tx) error {
		approval, err := scanApproval(tx.QueryRowContext(ctx, "SELECT "+approvalColumns+
			" FROM approvals WHERE state = 'pending' AND expires_at <= ?", now.UnixNano()))
		if errors.Is(err, ErrNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		task, err := getTask(ctx, tx, approval.TaskID)
		if err != nil {
			return err
		}
		return endApproval(ctx, tx, task, approval, "expired", Failed, "approval_expired")
	})
}

func endApproval(ctx context.Context, tx *sql.Tx, task Task, approval Approval, state, status, reason string) error {
	if task.Status != AwaitingApproval || task.Step != approval.Step {
		return fmt.Errorf("%w: task %s no longer awaits this approval", ErrConflict, task.ID)
	}
	result, err := tx.ExecContext(ctx, `UPDATE approvals SET state = ?
		WHERE id = ? AND state = 'pending' AND subject_hash = ?`, state, approval.ID, approval.Hash)
	if err != nil {
		return err
	}
	if err := requireChange(result); err != nil {
		return err
	}
	if err := recordFields(ctx, tx, task, "approval_"+state, map[string]string{
		"approval_id": approval.ID, "subject_hash": approval.Hash, "reason": reason,
	}); err != nil {
		return err
	}
	if status == Ready {
		_, err := tx.ExecContext(ctx, "UPDATE tasks SET status = 'ready', step = step + 1 WHERE id = ?", task.ID)
		return err
	}
	return finish(ctx, tx, task, status, reason)
}
