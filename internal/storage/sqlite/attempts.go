package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
)

// Claim opens an attempt for the next task if a slot in 1..max_slots is free:
// the oldest eligible ready or queued task outside the local worker set. A
// queued task waits while a coordinator of its project has a due wake or an
// unreconciled interruption holds its project.
func (s *Store) Claim(ctx context.Context, retiring ...string) (tasks.Task, error) {
	var task tasks.Task
	var exclude string
	args := make([]any, 0, len(retiring))
	for _, id := range retiring {
		num, err := parseID(taskPrefix, id)
		if err != nil {
			return task, err
		}
		args = append(args, num)
	}
	if len(args) > 0 {
		exclude = " AND t.id NOT IN (?" + strings.Repeat(",?", len(args)-1) + ")"
	}
	err := s.write(ctx, func(tx *sql.Tx) error {
		var paused bool
		var maxSlots int
		if err := tx.QueryRowContext(ctx, "SELECT paused, max_slots FROM hub_state").Scan(&paused, &maxSlots); err != nil {
			return err
		}
		if paused {
			return storage.ErrPaused
		}
		var slotID int
		if err := tx.QueryRowContext(ctx, `WITH RECURSIVE nums(n) AS (
				SELECT 1 UNION ALL SELECT n + 1 FROM nums WHERE n < ?
			)
			SELECT n FROM nums WHERE NOT EXISTS (SELECT 1 FROM slots WHERE slot_id = n) ORDER BY n LIMIT 1`, maxSlots).Scan(&slotID); err != nil {
			return findError(err)
		}
		var err error
		task, err = scanTask(tx.QueryRowContext(ctx, `SELECT `+taskColumns+` `+taskFrom+`
			WHERE t.status IN ('ready', 'queued')`+exclude+`
			AND (t.status = 'ready' AND t.reason NOT IN (?, ?) OR (
				SELECT count(*) FROM tasks unfinished WHERE unfinished.project = t.project AND `+holdsProject+`
			) < COALESCE((SELECT max_parallel FROM project_dispatch_limits WHERE project = t.project), 1)
				-- While autonomy is paused no wake comes, so a due one holds nothing.
				AND ((SELECT autonomy_paused FROM hub_state) OR NOT EXISTS (SELECT 1 FROM tasks due INDEXED BY tasks_waiting
					WHERE due.status = 'waiting' AND (due.reason = ? OR due.reason LIKE ?) AND due.project = t.project))
				-- Task-only interruptions do not hold their project.
				AND NOT EXISTS (SELECT 1 FROM tasks held INDEXED BY tasks_unreconciled
					WHERE held.status = 'interrupted' AND held.reconciled_at IS NULL AND held.project = t.project
					AND NOT `+taskOnlyInterruption+`))
			ORDER BY t.id LIMIT 1`, append(args, tasks.ReadyPathChosen, tasks.ReadyAnswered, storage.WakeDue, storage.SendWakeDue+"%")...))
		if err != nil {
			return err
		}
		var attemptNo int
		if err := tx.QueryRowContext(ctx, "SELECT COALESCE(MAX(attempt_no), 0) + 1 FROM attempts WHERE task_id = ?", task.Seq).Scan(&attemptNo); err != nil {
			return err
		}
		now := s.nowMillis()
		var attemptNum int64
		if err := tx.QueryRowContext(ctx, `INSERT INTO attempts (task_id, attempt_no, first_step, opened_at)
			VALUES (?, ?, ?, ?) RETURNING id`, task.Seq, attemptNo, task.Step, now).Scan(&attemptNum); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO slots (slot_id, attempt_id, task_id, claimed_at)
			VALUES (?, ?, ?, ?)`, slotID, attemptNum, task.Seq, now); err != nil {
			return err
		}
		// The session belongs to this attempt only; a later step must not inherit it.
		// From here on it holds its project, so the reason that says otherwise ends.
		if _, err := tx.ExecContext(ctx, `UPDATE tasks SET status = 'running', provider_session = NULL, resume_at = NULL,
			reason = CASE WHEN reason IN (?, ?) THEN '' ELSE reason END WHERE id = ?`, tasks.ReadyPathChosen, tasks.ReadyAnswered, task.Seq); err != nil {
			return err
		}
		task.AttemptID = formatID(attemptPrefix, attemptNum)
		task.Status = tasks.Running
		return recordFields(ctx, tx, task.Seq, attemptNum, task.Step, tasks.EventKind(tasks.Running), map[string]string{"attempt_id": task.AttemptID}, now)
	})
	if err != nil {
		return tasks.Task{}, err
	}
	return task, nil
}

// holdsProject selects the tasks that hold a reservation of their project. One
// that waits for a person to choose a path, answer a question or approve its start
// holds none, nor does it get one back until it is claimed again.
const holdsProject = `status IN ('running', 'cancelling', 'awaiting_approval', 'ready', 'paused')
	AND reason NOT IN ('` + tasks.PauseDecisionNeeded + `', '` + tasks.PauseAnswerNeeded + `', '` + tasks.PauseStartApproval + `', '` + tasks.ReadyPathChosen + `', '` + tasks.ReadyAnswered + `')`

func ownedTask(ctx context.Context, tx *sql.Tx, taskNum, attemptNum int64) (tasks.Task, error) {
	task, err := getTask(ctx, tx, taskNum)
	if err != nil {
		return tasks.Task{}, err
	}
	if attemptNum <= 0 || task.AttemptID != formatID(attemptPrefix, attemptNum) {
		return tasks.Task{}, fmt.Errorf("%w: attempt does not own task %s", storage.ErrConflict, task.ID)
	}
	return task, nil
}

// Advance records evidence for the current step under the owning attempt and
// moves the cursor forward, or back to a rework target with a review_revise
// event. Any usage entries are written in the same transaction.
func (s *Store) Advance(ctx context.Context, id, attempt string, completion storage.StepCompletion, usage ...storage.StepUsage) error {
	evidence := completion.Evidence
	if len(evidence) > maxEvidenceBytes {
		return errors.New("step evidence exceeds 64 KiB")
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
		if !json.Valid(evidence) {
			return errors.New("step evidence must be valid JSON")
		}
		next, revise := task.Step+1, []byte(nil)
		if rework := completion.Rework; rework != nil {
			if next, revise, err = reworkRound(ctx, tx, task, *rework); err != nil {
				return err
			}
		}
		if _, err := tx.ExecContext(ctx, `UPDATE tasks SET step = ?,
			revise_session = CASE WHEN ? IS NULL THEN revise_session ELSE NULLIF(?, '') END WHERE id = ?`,
			next, completion.ReviseSession, completion.ReviseSession, taskNum); err != nil {
			return err
		}
		now := s.nowMillis()
		if err := record(ctx, tx, taskNum, attemptNum, task.Step, tasks.StepCompleted, evidence, now); err != nil {
			return err
		}
		if revise != nil {
			if err := record(ctx, tx, taskNum, attemptNum, task.Step, tasks.ReviewRevise, revise, now); err != nil {
				return err
			}
		}
		for _, u := range usage {
			if err := insertStepUsage(ctx, tx, taskNum, attemptNum, u); err != nil {
				return err
			}
		}
		return nil
	})
}

// PassSteps records one event for each step that the task goes past without
// running it and moves the cursor after them, under the owning attempt.
func (s *Store) PassSteps(ctx context.Context, id, attempt string, events []tasks.Event) error {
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
		return s.passSteps(ctx, tx, task, attemptNum, events)
	})
}

func (s *Store) passSteps(ctx context.Context, tx *sql.Tx, task tasks.Task, attemptNum int64, events []tasks.Event) error {
	now := s.nowMillis()
	for i, event := range events {
		if event.Kind != tasks.StepDecided && event.Kind != tasks.StepSkipped || event.Step != task.Step+i {
			return fmt.Errorf("%w: event %s of step %d cannot move task %s past step %d", storage.ErrConflict, event.Kind, event.Step, task.ID, task.Step+i)
		}
		if err := record(ctx, tx, task.Seq, attemptNum, event.Step, event.Kind, event.Data, now); err != nil {
			return err
		}
	}
	_, err := tx.ExecContext(ctx, "UPDATE tasks SET step = ? WHERE id = ?", task.Step+len(events), task.Seq)
	return err
}

// reworkRound checks the round budget of the task's current step and returns
// the target step and the review_revise event data. It returns
// ErrReworkLimit when the committed rounds reach the budget.
func reworkRound(ctx context.Context, tx *sql.Tx, task tasks.Task, rework storage.Rework) (int, []byte, error) {
	if rework.Target < 0 || rework.Target >= task.Step || rework.MaxRounds < 1 {
		return 0, nil, fmt.Errorf("%w: rework of step %d cannot target step %d", storage.ErrConflict, task.Step, rework.Target)
	}
	var used int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM events WHERE task_id = ? AND kind = ? AND step = ?`,
		task.Seq, tasks.ReviewRevise, task.Step).Scan(&used); err != nil {
		return 0, nil, err
	}
	if used >= rework.MaxRounds {
		return 0, nil, storage.ErrReworkLimit
	}
	data, err := json.Marshal(struct {
		Step      string `json:"step"`
		Target    string `json:"target"`
		Round     int    `json:"round"`
		MaxRounds int    `json:"max_rounds"`
		Verdict   string `json:"verdict"`
		Findings  string `json:"findings,omitempty"`
	}{rework.StepID, rework.TargetID, used + 1, rework.MaxRounds, clipUTF8(rework.Verdict, 64), clipUTF8(rework.Findings, maxMailboxFindingsBytes)})
	return rework.Target, data, err
}

// Finish closes an attempt after the caller reconciles the process and workspace.
// An interrupted status holds every project, as Interrupt with HoldAll does.
// Any usage entries are written in the same transaction.
func (s *Store) Finish(ctx context.Context, id, attempt string, status tasks.Status, reason string, delivery tasks.Delivery, usage ...storage.StepUsage) error {
	if !status.Terminal() {
		return fmt.Errorf("%w: %s is not terminal", storage.ErrConflict, status)
	}
	return s.closeOwned(ctx, id, attempt, status, reason, delivery, storage.HoldAll, usage)
}

// Interrupt closes an attempt as interrupted and records hold on its
// interrupted event. Any usage entries are written in the same transaction.
func (s *Store) Interrupt(ctx context.Context, id, attempt, reason string, delivery tasks.Delivery, hold storage.Hold, usage ...storage.StepUsage) error {
	if hold != storage.HoldAll && hold != storage.HoldProject && hold != storage.HoldTask {
		return fmt.Errorf("%w: unknown hold %q", storage.ErrConflict, hold)
	}
	return s.closeOwned(ctx, id, attempt, tasks.Interrupted, reason, delivery, hold, usage)
}

func (s *Store) closeOwned(ctx context.Context, id, attempt string, status tasks.Status, reason string, delivery tasks.Delivery, hold storage.Hold, usage []storage.StepUsage) error {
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
		if task.Status == tasks.Cancelling && status != tasks.Interrupted && status != tasks.Cancelled {
			// A cancelled task delivers nothing, even if its branch was just created.
			status, reason, delivery = tasks.Cancelled, "cancel_requested", tasks.Delivery{}
		}
		for _, u := range usage {
			if err := insertStepUsage(ctx, tx, taskNum, attemptNum, u); err != nil {
				return err
			}
		}
		return s.finish(ctx, tx, task, attemptNum, status, reason, delivery, hold)
	})
}

// finish ends task with status. hold applies only to an interrupted status:
// Claim holds the project for HoldProject and HoldAll. HoldAll also pauses dispatch.
func (s *Store) finish(ctx context.Context, tx *sql.Tx, task tasks.Task, attemptNum int64, status tasks.Status, reason string, delivery tasks.Delivery, hold storage.Hold) error {
	now := s.nowMillis()
	if attemptNum > 0 {
		if _, err := tx.ExecContext(ctx, "DELETE FROM slots WHERE task_id = ?", task.Seq); err != nil {
			return err
		}
		if err := closeAttempt(ctx, tx, attemptNum, status, now); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `UPDATE tasks
		SET status = ?, reason = ?, resume_at = NULL, provider_session = NULL, revise_session = NULL,
		    delivered_branch = NULLIF(?, ''), delivered_commit = NULLIF(?, ''),
		    finished_at = ?
		WHERE id = ?`, status, reason, delivery.Branch, delivery.Commit, now, task.Seq); err != nil {
		return err
	}
	fields := map[string]string{"reason": reason}
	if status == tasks.Interrupted {
		fields["hold"] = string(hold)
	}
	if status == tasks.Interrupted && hold == storage.HoldAll {
		if _, err := tx.ExecContext(ctx, "UPDATE hub_state SET paused = 1, updated_at = ?", now); err != nil {
			return err
		}
		if err := recordFields(ctx, tx, 0, 0, 0, tasks.HubPaused, map[string]string{"source": "recovery", "reason": "task " + task.ID + " interrupted"}, now); err != nil {
			return err
		}
	}
	if attemptNum > 0 {
		fields["attempt_id"] = formatID(attemptPrefix, attemptNum)
	}
	if err := recordFields(ctx, tx, task.Seq, attemptNum, task.Step, tasks.EventKind(status), fields, now); err != nil {
		return err
	}
	if status == tasks.Succeeded && delivery.Into != "" {
		target := map[string]string{"into": delivery.Into, "method": delivery.Method}
		if err := recordFields(tasks.WithActor(ctx, tasks.Actor{Kind: tasks.ActorAuto}), tx, task.Seq, attemptNum, task.Step, tasks.DeliveryStarted, target, now); err != nil {
			return err
		}
	}
	return postMailbox(ctx, tx, task, terminalMailboxKind(status, reason), status, reason, "", delivery, now)
}

func closeAttempt(ctx context.Context, tx *sql.Tx, attemptNum int64, outcome tasks.Status, closedAt int64) error {
	result, err := tx.ExecContext(ctx, "UPDATE attempts SET closed_at = ?, outcome = ? WHERE id = ? AND closed_at IS NULL",
		closedAt, outcome, attemptNum)
	if err != nil {
		return err
	}
	return requireChange(result)
}

// Requeue readies the task of an attempt that the daemon ended to stop. A task
// that was being cancelled is cancelled.
func (s *Store) Requeue(ctx context.Context, id, attempt string, usage ...storage.StepUsage) error {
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
		for _, u := range usage {
			if err := insertStepUsage(ctx, tx, taskNum, attemptNum, u); err != nil {
				return err
			}
		}
		if task.Status == tasks.Cancelling {
			return s.finish(ctx, tx, task, attemptNum, tasks.Cancelled, "cancel_requested", tasks.Delivery{}, storage.HoldAll)
		}
		return s.requeue(ctx, tx, task, attemptNum, false)
	})
}

// requeue closes the attempt as interrupted and readies its task, which keeps
// its step, workspace and project reservation. orphaned marks an attempt whose
// daemon was killed.
func (s *Store) requeue(ctx context.Context, tx *sql.Tx, task tasks.Task, attemptNum int64, orphaned bool) error {
	now := s.nowMillis()
	if _, err := tx.ExecContext(ctx, "DELETE FROM slots WHERE task_id = ?", task.Seq); err != nil {
		return err
	}
	if err := closeAttempt(ctx, tx, attemptNum, tasks.Interrupted, now); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "UPDATE tasks SET status = 'ready', reason = '' WHERE id = ?", task.Seq); err != nil {
		return err
	}
	data, err := json.Marshal(struct {
		Attempt  string `json:"attempt_id"`
		Reason   string `json:"reason"`
		Orphaned bool   `json:"orphaned,omitempty"`
	}{formatID(attemptPrefix, attemptNum), tasks.ReadyDaemonStopped, orphaned})
	if err != nil {
		return err
	}
	return record(ctx, tx, task.Seq, attemptNum, task.Step, tasks.EventKind(tasks.Ready), data, now)
}
