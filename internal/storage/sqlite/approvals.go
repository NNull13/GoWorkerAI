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
)

// approvalColumns ends with the revisions requested at the same gate before the approval.
const approvalColumns = `id, task_id, attempt_id, step, subject_hash, subject, state, expires_at,
	COALESCE(feedback, ''), max_revisions,
	(SELECT COUNT(*) FROM approvals earlier WHERE earlier.task_id = approvals.task_id
		AND earlier.step = approvals.step AND earlier.state = 'changes_requested' AND earlier.seq < approvals.seq)`

// PauseApproval closes the owning attempt and frees the execution slot while
// the task waits for a decision.
func (s *Store) PauseApproval(ctx context.Context, id, attempt string, gate storage.Gate) error {
	if len(gate.Subject) > 256<<10 {
		return errors.New("approval subject exceeds 256 KiB")
	}
	if gate.Hash == "" || !json.Valid(gate.Subject) || gate.Expires.IsZero() || gate.MaxRevisions < 0 {
		return errors.New("approval requires a hash, JSON subject, and expiry")
	}
	return s.write(ctx, func(tx *sql.Tx) error {
		task, err := ownedTask(ctx, tx, id, attempt)
		if err != nil {
			return err
		}
		if task.Status == tasks.Cancelling {
			return storage.ErrCancelRequested
		}
		var approvalID string
		if err := tx.QueryRowContext(ctx, `INSERT INTO approvals
			(task_id, attempt_id, step, subject_hash, subject, expires_at, session_id, max_revisions)
			VALUES (?, ?, ?, ?, ?, ?, NULLIF(?, ''), ?) RETURNING id`,
			id, attempt, task.Step, gate.Hash, gate.Subject, gate.Expires.UnixNano(), gate.Session, gate.MaxRevisions).Scan(&approvalID); err != nil {
			return err
		}
		if err := closeAttempt(ctx, tx, task, tasks.AwaitingApproval); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "UPDATE tasks SET status = 'awaiting_approval', attempt_id = NULL WHERE id = ?", id); err != nil {
			return err
		}
		return recordFields(ctx, tx, task, tasks.EventKind(tasks.AwaitingApproval), map[string]string{
			"approval_id": approvalID, "subject_hash": gate.Hash, "attempt_id": attempt,
		})
	})
}

// Approval returns an approval record by ID.
func (s *Store) Approval(ctx context.Context, id string) (tasks.Approval, error) {
	return getApproval(ctx, s.readDB, id)
}

// Approvals lists pending decisions in the order they were created.
func (s *Store) Approvals(ctx context.Context) ([]tasks.Approval, error) {
	rows, err := s.readDB.QueryContext(ctx, "SELECT "+approvalColumns+" FROM approvals WHERE state = 'pending' ORDER BY seq")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	approvals := []tasks.Approval{}
	for rows.Next() {
		approval, err := scanApproval(rows)
		if err != nil {
			return nil, err
		}
		approvals = append(approvals, approval)
	}
	return approvals, rows.Err()
}

func getApproval(ctx context.Context, db taskQueryer, id string) (tasks.Approval, error) {
	return scanApproval(db.QueryRowContext(ctx, "SELECT "+approvalColumns+" FROM approvals WHERE id = ?", id))
}

func pendingApproval(ctx context.Context, db taskQueryer, taskID string) (tasks.Approval, error) {
	return scanApproval(db.QueryRowContext(ctx, "SELECT "+approvalColumns+" FROM approvals WHERE task_id = ? AND state = 'pending'", taskID))
}

func scanApproval(row scanner) (tasks.Approval, error) {
	var approval tasks.Approval
	var expires int64
	err := row.Scan(&approval.ID, &approval.TaskID, &approval.AttemptID, &approval.Step, &approval.Hash,
		&approval.Subject, &approval.State, &expires, &approval.Feedback, &approval.MaxRevisions, &approval.Revisions)
	approval.Expires = time.Unix(0, expires).UTC()
	return approval, findError(err)
}

// Decide requires the complete hash of the pending subject and returns the committed decision.
func (s *Store) Decide(ctx context.Context, id, hash string, decision tasks.Decision, reason string) (tasks.Approval, error) {
	var approval tasks.Approval
	err := s.write(ctx, func(tx *sql.Tx) error {
		var err error
		approval, err = getApproval(ctx, tx, id)
		if err != nil {
			return err
		}
		if approval.State != tasks.Pending || hash != approval.Hash || approval.Expires.UnixNano() <= s.now().UnixNano() {
			return fmt.Errorf("%w: approval %s is stale or does not match its subject", storage.ErrConflict, id)
		}
		task, err := getTask(ctx, tx, approval.TaskID)
		if err != nil {
			return err
		}
		switch decision {
		case tasks.Approve:
			err = endApproval(ctx, tx, task, approval, tasks.Approved, tasks.Ready, reason)
			approval.State = tasks.Approved
			return err
		case tasks.Reject:
			if reason == "" {
				reason = "approval_rejected"
			}
			err = endApproval(ctx, tx, task, approval, tasks.Rejected, tasks.Failed, reason)
			approval.State = tasks.Rejected
			return err
		default:
			return fmt.Errorf("%w: unknown approval decision %q", storage.ErrConflict, decision)
		}
	})
	if err != nil {
		return tasks.Approval{}, err
	}
	return approval, nil
}

// RequestChanges ends a pending approval with feedback and readies the task to
// run its step again, resuming the provider session stored with the gate.
func (s *Store) RequestChanges(ctx context.Context, id, hash, feedback string, step int) (tasks.Approval, error) {
	if feedback == "" || len(feedback) > tasks.MaxFeedbackBytes || step < 0 {
		return tasks.Approval{}, fmt.Errorf("%w: invalid request for changes", storage.ErrConflict)
	}
	var approval tasks.Approval
	err := s.write(ctx, func(tx *sql.Tx) error {
		var err error
		approval, err = getApproval(ctx, tx, id)
		if err != nil {
			return err
		}
		if approval.State != tasks.Pending || hash != approval.Hash || approval.Expires.UnixNano() <= s.now().UnixNano() {
			return fmt.Errorf("%w: approval %s is stale or does not match its subject", storage.ErrConflict, id)
		}
		task, err := getTask(ctx, tx, approval.TaskID)
		if err != nil {
			return err
		}
		if task.Status != tasks.AwaitingApproval || task.Step != approval.Step || step >= approval.Step {
			return fmt.Errorf("%w: task %s no longer awaits this approval", storage.ErrConflict, task.ID)
		}
		if approval.Revisions >= approval.MaxRevisions {
			return fmt.Errorf("%w: approval %s allows %d revisions", storage.ErrRevisionLimit, id, approval.MaxRevisions)
		}
		var session sql.NullString
		if err := tx.QueryRowContext(ctx, "SELECT session_id FROM approvals WHERE id = ?", id).Scan(&session); err != nil {
			return err
		}
		result, err := tx.ExecContext(ctx, `UPDATE approvals SET state = 'changes_requested', feedback = ?
			WHERE id = ? AND state = 'pending' AND subject_hash = ?`, feedback, id, hash)
		if err != nil {
			return err
		}
		if err := requireChange(result); err != nil {
			return err
		}
		// The reviewed work runs again from its agent step in the stored session.
		if _, err := tx.ExecContext(ctx, "UPDATE tasks SET status = 'ready', step = ?, session_id = ? WHERE id = ?", step, session, task.ID); err != nil {
			return err
		}
		data, err := json.Marshal(struct {
			ApprovalID     string `json:"approval_id"`
			SubjectHash    string `json:"subject_hash"`
			Revision       int    `json:"revision"`
			FeedbackLength int    `json:"feedback_length"`
		}{id, hash, approval.Revisions + 1, len(feedback)})
		if err != nil {
			return err
		}
		approval.State, approval.Feedback = tasks.ChangesRequested, feedback
		return record(ctx, tx, task, tasks.ApprovalChangesRequested, data)
	})
	if err != nil {
		return tasks.Approval{}, err
	}
	return approval, nil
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
		atPendingGate := approval.State == tasks.Pending && task.Status == tasks.AwaitingApproval && task.Step == approval.Step
		atApprovedGate := approval.State == tasks.Approved && task.Status == tasks.Ready && task.Step == approval.Step+1
		if hash != approval.Hash || (!atPendingGate && !atApprovedGate) {
			return fmt.Errorf("%w: approval %s cannot be superseded", storage.ErrConflict, id)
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
		return recordFields(ctx, tx, task, tasks.ApprovalSuperseded, map[string]string{"approval_id": id})
	})
}

// Expire marks a pending approval expired once its deadline is reached.
func (s *Store) Expire(ctx context.Context, now time.Time) error {
	deadline := now.UnixNano()
	var hasExpired bool
	if err := s.readDB.QueryRowContext(ctx,
		"SELECT EXISTS(SELECT 1 FROM approvals WHERE state = 'pending' AND expires_at <= ?)",
		deadline).Scan(&hasExpired); err != nil || !hasExpired {
		return err
	}
	return s.writeIf(ctx, func(tx *sql.Tx) (bool, error) {
		rows, err := tx.QueryContext(ctx, "SELECT "+approvalColumns+" FROM approvals WHERE state = 'pending' AND expires_at <= ?", deadline)
		if err != nil {
			return false, err
		}
		var approvals []tasks.Approval
		for rows.Next() {
			approval, err := scanApproval(rows)
			if err != nil {
				rows.Close()
				return false, err
			}
			approvals = append(approvals, approval)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return false, err
		}
		rows.Close()
		for _, approval := range approvals {
			task, err := getTask(ctx, tx, approval.TaskID)
			if err != nil {
				return false, err
			}
			if err := endApproval(ctx, tx, task, approval, tasks.Expired, tasks.Failed, "approval_expired"); err != nil {
				return false, err
			}
		}
		return len(approvals) > 0, nil
	})
}

func endApproval(ctx context.Context, tx *sql.Tx, task tasks.Task, approval tasks.Approval, state tasks.ApprovalState, status tasks.Status, reason string) error {
	if task.Status != tasks.AwaitingApproval || task.Step != approval.Step {
		return fmt.Errorf("%w: task %s no longer awaits this approval", storage.ErrConflict, task.ID)
	}
	result, err := tx.ExecContext(ctx, `UPDATE approvals SET state = ?
		WHERE id = ? AND state = 'pending' AND subject_hash = ?`, state, approval.ID, approval.Hash)
	if err != nil {
		return err
	}
	if err := requireChange(result); err != nil {
		return err
	}
	if err := recordFields(ctx, tx, task, tasks.EventKind("approval_"+state), map[string]string{
		"approval_id": approval.ID, "subject_hash": approval.Hash, "reason": reason,
	}); err != nil {
		return err
	}
	if status == tasks.Ready {
		_, err := tx.ExecContext(ctx, "UPDATE tasks SET status = 'ready', step = step + 1 WHERE id = ?", task.ID)
		return err
	}
	return finish(ctx, tx, task, status, reason, tasks.Delivery{})
}
