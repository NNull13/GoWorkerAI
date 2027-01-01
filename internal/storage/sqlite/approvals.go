package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

// approvalColumns ends with the revisions requested at the same gate before the approval.
const approvalColumns = `id, task_id, attempt_id, step, subject_hash, subject, state, expires_at,
	COALESCE(feedback, ''), max_revisions,
	(SELECT COUNT(*) FROM approvals earlier WHERE earlier.task_id = approvals.task_id
		AND earlier.step = approvals.step AND earlier.state = 'changes_requested' AND earlier.id < approvals.id)`

// PauseApproval closes the owning attempt and frees the execution slot while
// the task waits for a decision.
func (s *Store) PauseApproval(ctx context.Context, id, attempt string, gate storage.Gate) error {
	if len(gate.Subject) > maxSubjectBytes {
		return errors.New("approval subject exceeds 256 KiB")
	}
	if gate.Hash == "" || !json.Valid(gate.Subject) || gate.Expires.IsZero() || gate.MaxRevisions < 0 {
		return errors.New("approval requires a hash, JSON subject, and expiry")
	}
	if gate.MaxRevisions > 5 {
		return errors.New("approval max_revisions must be between 0 and 5")
	}
	taskNum, err := parseID(taskPrefix, id)
	if err != nil {
		return err
	}
	attemptNum, err := parseID(attemptPrefix, attempt)
	if err != nil {
		return fmt.Errorf("%w: attempt does not own task %s", storage.ErrConflict, id)
	}
	return s.write(ctx, func(tx *sql.Tx) error {
		task, err := ownedTask(ctx, tx, taskNum, attemptNum)
		if err != nil {
			return err
		}
		if task.Status == tasks.Cancelling {
			return storage.ErrCancelRequested
		}
		if gate.Revision != "" && gate.Revision != task.Revision {
			return storage.ErrRepinStale
		}
		now := s.nowMillis()
		var approvalNum int64
		if err := tx.QueryRowContext(ctx, `INSERT INTO approvals
			(task_id, attempt_id, step, subject_hash, subject, max_revisions, created_at, expires_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?) RETURNING id`,
			taskNum, attemptNum, task.Step, gate.Hash, string(gate.Subject), gate.MaxRevisions, now, gate.Expires.UTC().UnixMilli()).Scan(&approvalNum); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "DELETE FROM slots WHERE task_id = ?", taskNum); err != nil {
			return err
		}
		if err := closeAttempt(ctx, tx, attemptNum, tasks.AwaitingApproval, now); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "UPDATE tasks SET status = 'awaiting_approval', provider_session = NULLIF(?, '') WHERE id = ?", gate.Session, taskNum); err != nil {
			return err
		}
		if err := recordFields(ctx, tx, taskNum, attemptNum, task.Step, tasks.EventKind(tasks.AwaitingApproval), map[string]string{
			"approval_id": formatID(approvalPrefix, approvalNum), "subject_hash": gate.Hash, "attempt_id": attempt,
		}, now); err != nil {
			return err
		}
		return postMailbox(ctx, tx, task, workflows.MailboxApprovalRequested, tasks.AwaitingApproval, "", "", tasks.Delivery{}, now)
	})
}

// Approval returns an approval record by ID.
func (s *Store) Approval(ctx context.Context, id string) (tasks.Approval, error) {
	approvalNum, err := parseID(approvalPrefix, id)
	if err != nil {
		return tasks.Approval{}, err
	}
	approval, _, _, err := getApproval(ctx, s.readDB, approvalNum)
	if errors.Is(err, storage.ErrNotFound) {
		return tasks.Approval{}, storage.Describe(storage.ErrNotFound, "approval %s does not exist: run goworker approvals list to see the pending ones", id)
	}
	return approval, err
}

// Approvals lists pending decisions in the order they were created.
func (s *Store) Approvals(ctx context.Context) ([]tasks.Approval, error) {
	rows, err := s.readDB.QueryContext(ctx, "SELECT "+approvalColumns+" FROM approvals WHERE state = 'pending' ORDER BY id")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	approvals := []tasks.Approval{}
	for rows.Next() {
		approval, _, _, err := scanApproval(rows)
		if err != nil {
			return nil, err
		}
		approvals = append(approvals, approval)
	}
	return approvals, rows.Err()
}

func getApproval(ctx context.Context, db taskQueryer, approvalNum int64) (tasks.Approval, int64, int64, error) {
	return scanApproval(db.QueryRowContext(ctx, "SELECT "+approvalColumns+" FROM approvals WHERE id = ?", approvalNum))
}

func pendingApproval(ctx context.Context, db taskQueryer, taskNum int64) (tasks.Approval, error) {
	approval, _, _, err := scanApproval(db.QueryRowContext(ctx, "SELECT "+approvalColumns+" FROM approvals WHERE task_id = ? AND state = 'pending'", taskNum))
	return approval, err
}

func scanApproval(row scanner) (tasks.Approval, int64, int64, error) {
	var approval tasks.Approval
	var approvalNum, taskNum, attemptNum int64
	var subject string
	var expires int64
	err := row.Scan(&approvalNum, &taskNum, &attemptNum, &approval.Step, &approval.Hash,
		&subject, &approval.State, &expires, &approval.Feedback, &approval.MaxRevisions, &approval.Revisions)
	if err != nil {
		return tasks.Approval{}, 0, 0, findError(err)
	}
	approval.ID = formatID(approvalPrefix, approvalNum)
	approval.TaskID = formatID(taskPrefix, taskNum)
	approval.AttemptID = formatID(attemptPrefix, attemptNum)
	approval.Subject = json.RawMessage(subject)
	approval.Expires = time.UnixMilli(expires).UTC()
	return approval, taskNum, attemptNum, nil
}

// Decide requires the complete hash of the pending subject and returns the committed decision.
func (s *Store) Decide(ctx context.Context, id, hash string, decision tasks.Decision, reason string) (tasks.Approval, error) {
	return s.decide(ctx, id, hash, decision, reason, tasks.ActionAnswer{})
}

// ApproveAction approves an action with what a person answered about it. The
// approval keeps the action as it was proposed, and its event has the answer.
func (s *Store) ApproveAction(ctx context.Context, id, hash, reason string, answer tasks.ActionAnswer) (tasks.Approval, error) {
	if len(answer.Data) > tasks.MaxActionData {
		return tasks.Approval{}, storage.Describe(storage.ErrConflict, "the data of an action is limited to %d KiB", tasks.MaxActionData>>10)
	}
	return s.decide(ctx, id, hash, tasks.Approve, reason, answer)
}

func (s *Store) decide(ctx context.Context, id, hash string, decision tasks.Decision, reason string, answer tasks.ActionAnswer) (tasks.Approval, error) {
	approvalNum, err := parseID(approvalPrefix, id)
	if err != nil {
		return tasks.Approval{}, err
	}
	var approval tasks.Approval
	err = s.write(ctx, func(tx *sql.Tx) error {
		var taskNum int64
		var err error
		approval, taskNum, _, err = getApproval(ctx, tx, approvalNum)
		if err != nil {
			return err
		}
		if approval.State != tasks.Pending || hash != approval.Hash || approval.Expires.UnixMilli() <= s.nowMillis() {
			return storage.Describe(storage.ErrConflict, "approval %s is stale or does not match its subject", id)
		}
		task, err := getTask(ctx, tx, taskNum)
		if err != nil {
			return err
		}
		switch decision {
		case tasks.Approve:
			err = s.endApproval(ctx, tx, task, approval, tasks.Approved, tasks.Ready, reason, answer)
			approval.State = tasks.Approved
			return err
		case tasks.Reject:
			if reason == "" {
				reason = "approval_rejected"
			}
			err = s.endApproval(ctx, tx, task, approval, tasks.Rejected, tasks.TaskRejected, reason, tasks.ActionAnswer{})
			approval.State = tasks.Rejected
			return err
		default:
			return storage.Describe(storage.ErrConflict, "unknown approval decision %q", decision)
		}
	})
	if err != nil {
		return tasks.Approval{}, err
	}
	return approval, nil
}

// RequestChanges ends a pending approval with feedback and readies the task to
// run its step again with the sessions already stored on the task.
func (s *Store) RequestChanges(ctx context.Context, id, hash, feedback string, step int) (tasks.Approval, error) {
	if feedback == "" || len(feedback) > maxFeedbackBytes || step < 0 {
		return tasks.Approval{}, storage.Describe(storage.ErrConflict, "invalid request for changes")
	}
	approvalNum, err := parseID(approvalPrefix, id)
	if err != nil {
		return tasks.Approval{}, err
	}
	var approval tasks.Approval
	err = s.write(ctx, func(tx *sql.Tx) error {
		var taskNum, attemptNum int64
		var err error
		approval, taskNum, attemptNum, err = getApproval(ctx, tx, approvalNum)
		if err != nil {
			return err
		}
		if approval.State != tasks.Pending || hash != approval.Hash || approval.Expires.UnixMilli() <= s.nowMillis() {
			return storage.Describe(storage.ErrConflict, "approval %s is stale or does not match its subject", id)
		}
		task, err := getTask(ctx, tx, taskNum)
		if err != nil {
			return err
		}
		if task.Status != tasks.AwaitingApproval || task.Step != approval.Step || step >= approval.Step {
			return storage.Describe(storage.ErrConflict, "task %s no longer awaits this approval", task.ID)
		}
		if approval.Revisions >= approval.MaxRevisions {
			return fmt.Errorf("%w: approval %s allows %d revisions", storage.ErrRevisionLimit, id, approval.MaxRevisions)
		}
		now := s.nowMillis()
		result, err := tx.ExecContext(ctx, `UPDATE approvals SET state = 'changes_requested', feedback = ?, decided_at = ?
			WHERE id = ? AND state = 'pending' AND subject_hash = ?`, feedback, now, approvalNum, hash)
		if err != nil {
			return err
		}
		if err := requireChange(result); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "UPDATE tasks SET status = 'ready', step = ? WHERE id = ?", step, taskNum); err != nil {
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
		if err := record(ctx, tx, taskNum, attemptNum, task.Step, tasks.ApprovalChangesRequested, data, now); err != nil {
			return err
		}
		return postMailbox(ctx, tx, task, workflows.MailboxApprovalDecided, tasks.Ready, "", string(tasks.ChangesRequested), tasks.Delivery{}, now)
	})
	if err != nil {
		return tasks.Approval{}, err
	}
	return approval, nil
}

// Supersede invalidates an unconsumed decision and prepares the task to rebuild its gate.
func (s *Store) Supersede(ctx context.Context, id, hash string) error {
	approvalNum, err := parseID(approvalPrefix, id)
	if err != nil {
		return err
	}
	return s.write(ctx, func(tx *sql.Tx) error {
		approval, taskNum, attemptNum, err := getApproval(ctx, tx, approvalNum)
		if err != nil {
			return err
		}
		task, err := getTask(ctx, tx, taskNum)
		if err != nil {
			return err
		}
		atPendingGate := approval.State == tasks.Pending && task.Status == tasks.AwaitingApproval && task.Step == approval.Step
		atApprovedGate := approval.State == tasks.Approved && task.Status == tasks.Ready && task.Step == stepAfter(approval)
		if hash != approval.Hash || (!atPendingGate && !atApprovedGate) {
			return fmt.Errorf("%w: approval %s cannot be superseded", storage.ErrConflict, id)
		}
		return supersede(ctx, tx, approval, approvalNum, taskNum, attemptNum, s.nowMillis())
	})
}

// reopenGate invalidates only the latest unconsumed approval.
func reopenGate(ctx context.Context, tx *sql.Tx, task tasks.Task, now int64) error {
	var num int64
	err := tx.QueryRowContext(ctx, "SELECT id FROM approvals WHERE task_id = ? ORDER BY id DESC LIMIT 1", task.Seq).Scan(&num)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	approval, taskNum, attemptNum, err := getApproval(ctx, tx, num)
	if err != nil {
		return err
	}
	if (approval.State == tasks.Pending && task.Status == tasks.AwaitingApproval && task.Step == approval.Step) ||
		(approval.State == tasks.Approved && task.Status == tasks.Ready && task.Step == stepAfter(approval)) {
		return supersede(ctx, tx, approval, num, taskNum, attemptNum, now)
	}
	return nil
}

func supersede(ctx context.Context, tx *sql.Tx, approval tasks.Approval, approvalNum, taskNum, attemptNum, now int64) error {
	result, err := tx.ExecContext(ctx, `UPDATE approvals SET state = 'superseded', decided_at = ?
			WHERE id = ? AND state = ? AND subject_hash = ?`, now, approvalNum, approval.State, approval.Hash)
	if err != nil {
		return err
	}
	if err := requireChange(result); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "UPDATE tasks SET status = 'ready', step = ? WHERE id = ?", approval.Step, taskNum); err != nil {
		return err
	}
	return recordFields(ctx, tx, taskNum, attemptNum, approval.Step, tasks.ApprovalSuperseded, map[string]string{"approval_id": approval.ID}, now)
}

// Expire marks a pending approval expired once its deadline is reached.
func (s *Store) Expire(ctx context.Context, now time.Time) error {
	deadline := now.UTC().UnixMilli()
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
		type expiredRow struct {
			approval tasks.Approval
			taskNum  int64
		}
		var expired []expiredRow
		for rows.Next() {
			approval, taskNum, _, err := scanApproval(rows)
			if err != nil {
				rows.Close()
				return false, err
			}
			expired = append(expired, expiredRow{approval: approval, taskNum: taskNum})
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return false, err
		}
		rows.Close()
		for _, item := range expired {
			task, err := getTask(ctx, tx, item.taskNum)
			if err != nil {
				return false, err
			}
			if err := s.endApproval(ctx, tx, task, item.approval, tasks.Expired, tasks.Failed, "approval_expired", tasks.ActionAnswer{}); err != nil {
				return false, err
			}
		}
		return len(expired) > 0, nil
	})
}

func (s *Store) endApproval(ctx context.Context, tx *sql.Tx, task tasks.Task, approval tasks.Approval, state tasks.ApprovalState, status tasks.Status, reason string, answer tasks.ActionAnswer) error {
	if task.Status != tasks.AwaitingApproval || task.Step != approval.Step {
		return storage.Describe(storage.ErrConflict, "task %s no longer awaits this approval", task.ID)
	}
	approvalNum, err := parseID(approvalPrefix, approval.ID)
	if err != nil {
		return err
	}
	attemptNum, _ := parseID(attemptPrefix, approval.AttemptID)
	now := s.nowMillis()
	result, err := tx.ExecContext(ctx, `UPDATE approvals SET state = ?, reason = NULLIF(?, ''), decided_at = ?
		WHERE id = ? AND state = 'pending' AND subject_hash = ?`, state, reason, now, approvalNum, approval.Hash)
	if err != nil {
		return err
	}
	if err := requireChange(result); err != nil {
		return err
	}
	data, err := json.Marshal(struct {
		ID     string `json:"approval_id"`
		Hash   string `json:"subject_hash"`
		Reason string `json:"reason"`
		tasks.ActionAnswer
	}{approval.ID, approval.Hash, reason, answer})
	if err != nil {
		return err
	}
	if err := record(ctx, tx, task.Seq, attemptNum, task.Step, tasks.EventKind("approval_"+state), data, now); err != nil {
		return err
	}
	if state == tasks.Approved || state == tasks.Rejected {
		if err := postMailbox(ctx, tx, task, workflows.MailboxApprovalDecided, status, reason, string(state), tasks.Delivery{}, now); err != nil {
			return err
		}
	}
	if status == tasks.Ready {
		_, err := tx.ExecContext(ctx, "UPDATE tasks SET status = 'ready', step = ?, provider_session = NULL, revise_session = NULL WHERE id = ?", stepAfter(approval), task.Seq)
		return err
	}
	return s.finish(ctx, tx, task, 0, status, reason, tasks.Delivery{}, storage.HoldAll)
}

// stepAfter returns the step that an approved task runs next. An approved action
// still has to happen, so its task stays at the step.
func stepAfter(approval tasks.Approval) int {
	var subject struct {
		Action *struct{} `json:"action"`
	}
	if json.Unmarshal(approval.Subject, &subject) == nil && subject.Action != nil {
		return approval.Step
	}
	return approval.Step + 1
}
