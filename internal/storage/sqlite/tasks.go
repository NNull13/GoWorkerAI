package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
)

const taskColumns = `t.id, t.revision_id, t.workflow, t.project, t.inputs, t.status, t.step, COALESCE(sl.attempt_id, 0), t.reason, t.delivered_branch, t.delivered_commit, t.resume_at, COALESCE(t.provider_session, ''), COALESCE(t.revise_session, ''), t.source, COALESCE(t.parent_task_id, 0), COALESCE(t.base_task_id, 0), t.handled_at, COALESCE(t.handled_note, '')`

const taskFrom = `FROM tasks t LEFT JOIN slots sl ON sl.task_id = t.id`

const taskReturning = `id, revision_id, workflow, project, inputs, status, step, 0, reason, delivered_branch, delivered_commit, resume_at, COALESCE(provider_session, ''), COALESCE(revise_session, ''), source, COALESCE(parent_task_id, 0), COALESCE(base_task_id, 0), handled_at, COALESCE(handled_note, '')`

// Existing returns a previously admitted task matching key and signature.
// If key belongs to a different request it returns that task with
// storage.ErrConflict.
func (s *Store) Existing(ctx context.Context, key, signature string) (tasks.Task, error) {
	return existing(ctx, s.readDB, key, signature)
}

func existing(ctx context.Context, db taskQueryer, key, signature string) (tasks.Task, error) {
	if key == "" {
		return tasks.Task{}, storage.ErrNotFound
	}
	var gotSignature string
	task, err := scanTask(db.QueryRowContext(ctx, "SELECT "+taskColumns+", t.signature "+taskFrom+" WHERE t.request_key = ?", key), &gotSignature)
	if err != nil {
		return tasks.Task{}, err
	}
	task.Deduplicated = true
	if signature != gotSignature {
		return task, fmt.Errorf("%w: idempotency key already belongs to a different request", storage.ErrConflict)
	}
	return task, nil
}

// Submit deduplicates before checking the active revision and queues a new request atomically.
func (s *Store) Submit(ctx context.Context, revision string, request storage.Request) (tasks.Task, error) {
	if len(request.Inputs) > maxInputsBytes {
		return tasks.Task{}, errors.New("task inputs exceed 128 KiB")
	}
	if len(request.Key) > maxRequestKeyBytes {
		return tasks.Task{}, fmt.Errorf("request key exceeds %d bytes", maxRequestKeyBytes)
	}
	inputs := request.Inputs
	if len(inputs) == 0 {
		inputs = json.RawMessage("{}")
	}
	if !json.Valid(inputs) {
		return tasks.Task{}, errors.New("task inputs must be valid JSON")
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
		if err := tx.QueryRowContext(ctx, "SELECT active_revision_id FROM hub_state").Scan(&active); err != nil {
			return false, err
		}
		if !active.Valid {
			return false, fmt.Errorf("%w: no active configuration", storage.ErrNotFound)
		}
		if active.String != revision {
			return false, fmt.Errorf("%w: active revision changed", storage.ErrConflict)
		}
		var parent any
		source := request.Source
		if source == "" {
			source = "operator"
		}
		if request.ParentTaskID != "" {
			parentID, err := parseID(taskPrefix, request.ParentTaskID)
			if err != nil {
				return false, err
			}
			parent = parentID
			if request.FollowUpLimit > 0 {
				var count int
				if err := tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM tasks INDEXED BY tasks_parent WHERE parent_task_id = ?", parentID).Scan(&count); err != nil {
					return false, err
				}
				if count >= request.FollowUpLimit {
					return false, storage.ErrFollowUpLimit
				}
			}
		}
		var base any
		if request.BaseTaskID != "" {
			if base, err = parseID(taskPrefix, request.BaseTaskID); err != nil {
				return false, err
			}
		}
		now := s.nowMillis()
		if request.Trigger != nil {
			if err := checkTriggerAdmission(ctx, tx, source, request.Trigger, now); err != nil {
				return false, err
			}
		}
		task, err = scanTask(tx.QueryRowContext(ctx, `INSERT INTO tasks
			(revision_id, workflow, project, inputs, request_key, signature, source, parent_task_id, parent_mailbox, base_task_id, created_at)
			VALUES (?, ?, ?, ?, NULLIF(?, ''), ?, ?, ?, ?, ?, ?)
			RETURNING `+taskReturning, revision, request.Workflow, request.Project, string(inputs), request.Key, request.Signature, source, parent,
			request.Mailbox && parent != nil, base, now))
		if err != nil {
			return false, err
		}
		if err := record(ctx, tx, task.Seq, 0, task.Step, tasks.EventKind(tasks.Queued), nil, now); err != nil {
			return false, err
		}
		if rule := request.Trigger; rule != nil {
			event := storage.TriggerEvent{Kind: tasks.TriggerAdmitted, ID: rule.ID, Item: rule.Item, Title: rule.Title, Reason: rule.Reason}
			if err := recordTrigger(ctx, tx, event, task.ID, now); err != nil {
				return false, err
			}
		}
		return true, nil
	})
	if err != nil {
		return tasks.Task{}, err
	}
	return task, nil
}

// Get returns a task by ID.
func (s *Store) Get(ctx context.Context, id string) (tasks.Task, error) {
	taskNum, err := parseID(taskPrefix, id)
	if err != nil {
		return tasks.Task{}, err
	}
	task, err := getTask(ctx, s.readDB, taskNum)
	if errors.Is(err, storage.ErrNotFound) {
		return tasks.Task{}, storage.Describe(storage.ErrNotFound, "task %s does not exist: run goworker list to see the tasks", id)
	}
	return task, err
}

func getTask(ctx context.Context, db taskQueryer, taskNum int64) (tasks.Task, error) {
	return scanTask(db.QueryRowContext(ctx, "SELECT "+taskColumns+" "+taskFrom+" WHERE t.id = ?", taskNum))
}

func scanTask(row scanner, extra ...any) (tasks.Task, error) {
	var task tasks.Task
	var taskNum, attemptNum, parentNum, baseNum int64
	var inputs string
	var branch, commit sql.NullString
	var resumeAt, handledAt sql.NullInt64
	fields := []any{&taskNum, &task.Revision, &task.Workflow, &task.Project,
		&inputs, &task.Status, &task.Step, &attemptNum, &task.Reason, &branch, &commit, &resumeAt, &task.SessionID,
		&task.ReviseSession, &task.Source, &parentNum, &baseNum, &handledAt, &task.HandledNote}
	err := row.Scan(append(fields, extra...)...)
	if err != nil {
		return tasks.Task{}, findError(err)
	}
	task.Seq = taskNum
	task.ID = formatID(taskPrefix, taskNum)
	task.Inputs = json.RawMessage(inputs)
	if attemptNum > 0 {
		task.AttemptID = formatID(attemptPrefix, attemptNum)
	}
	if parentNum > 0 {
		task.ParentID = formatID(taskPrefix, parentNum)
	}
	if baseNum > 0 {
		task.BaseTaskID = formatID(taskPrefix, baseNum)
	}
	if resumeAt.Valid {
		task.ResumeAt = time.UnixMilli(resumeAt.Int64).UTC()
	}
	if handledAt.Valid {
		task.HandledAt = time.UnixMilli(handledAt.Int64).UTC()
	}
	if branch.Valid && commit.Valid {
		task.Delivery = &tasks.Delivery{Branch: branch.String, Commit: commit.String}
	}
	return task, nil
}

// Children returns the IDs of the tasks whose parent is id, oldest first.
func (s *Store) Children(ctx context.Context, id string) ([]string, error) {
	taskNum, err := parseID(taskPrefix, id)
	if err != nil {
		return nil, err
	}
	return queryChildren(ctx, s.readDB, taskNum)
}

func queryChildren(ctx context.Context, q queryer, taskNum int64) ([]string, error) {
	rows, err := q.QueryContext(ctx, "SELECT id FROM tasks INDEXED BY tasks_parent WHERE parent_task_id = ? ORDER BY id", taskNum)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	children := []string{}
	for rows.Next() {
		var child int64
		if err := rows.Scan(&child); err != nil {
			return nil, err
		}
		children = append(children, formatID(taskPrefix, child))
	}
	return children, rows.Err()
}

// List returns all tasks ordered by FIFO sequence number.
func (s *Store) List(ctx context.Context) ([]tasks.Task, error) {
	rows, err := s.readDB.QueryContext(ctx, "SELECT "+taskColumns+" "+taskFrom+" ORDER BY t.id")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []tasks.Task{}
	for rows.Next() {
		task, err := scanTask(rows)
		if err != nil {
			return nil, err
		}
		result = append(result, task)
	}
	return result, rows.Err()
}

// taskPageQuery selects every unfinished task and, per finished status, the
// newest ?2 tasks below ?1 through tasks_dispatch (status, id), then keeps the
// newest ?2 of those. Only the rows of the page are read from tasks.
var taskPageQuery = func() string {
	open := []tasks.Status{tasks.Queued, tasks.Running, tasks.Cancelling, tasks.AwaitingApproval, tasks.Ready, tasks.Paused, tasks.Waiting}
	finished := []tasks.Status{tasks.Succeeded, tasks.Failed, tasks.Cancelled, tasks.Interrupted, tasks.TaskRejected}
	quoted := func(statuses []tasks.Status) []string {
		out := make([]string, len(statuses))
		for i, status := range statuses {
			out[i] = "'" + string(status) + "'"
		}
		return out
	}
	newest := make([]string, len(finished))
	for i, status := range finished {
		newest[i] = "SELECT id FROM (SELECT id FROM tasks WHERE status = '" + string(status) + "' AND id < ?1 ORDER BY id DESC LIMIT ?2)"
	}
	return `WITH page(id) AS (
			SELECT id FROM tasks WHERE status IN (` + strings.Join(quoted(open), ", ") + `)
			UNION ALL
			SELECT id FROM (` + strings.Join(newest, " UNION ALL ") + ` ORDER BY id DESC LIMIT ?2)
		)
		SELECT ` + taskColumns + `, t.status IN ('failed', 'interrupted') AND EXISTS (
			SELECT 1 FROM tasks newer WHERE newer.id > t.id AND newer.workflow = t.workflow AND newer.project = t.project
			AND newer.parent_task_id IS t.parent_task_id AND newer.base_task_id IS t.base_task_id AND json(newer.inputs) = json(t.inputs))
		FROM page JOIN tasks t ON t.id = page.id LEFT JOIN slots sl ON sl.task_id = t.id ORDER BY t.id`
}()

// ListPage returns every unfinished task and the newest limit finished tasks
// below before (all of them when before is empty), oldest first. Next names
// the oldest finished task returned when older ones remain.
func (s *Store) ListPage(ctx context.Context, limit int, before string) (storage.TaskPage, error) {
	ceiling := int64(math.MaxInt64)
	if before != "" {
		id, err := parseID(taskPrefix, before)
		if err != nil {
			return storage.TaskPage{}, err
		}
		ceiling = id
	}
	// One more finished task than asked for says whether older ones remain.
	rows, err := s.readDB.QueryContext(ctx, taskPageQuery, ceiling, limit+1)
	if err != nil {
		return storage.TaskPage{}, err
	}
	defer rows.Close()
	var page storage.TaskPage
	finished := 0
	for rows.Next() {
		var superseded bool
		task, scanErr := scanTask(rows, &superseded)
		if scanErr != nil {
			return storage.TaskPage{}, scanErr
		}
		task.Superseded = superseded
		if task.Status.Terminal() {
			finished++
		}
		page.Tasks = append(page.Tasks, task)
	}
	if rowsErr := rows.Err(); rowsErr != nil {
		return storage.TaskPage{}, rowsErr
	}
	if finished > limit {
		// Drop the extra, oldest finished task; the next oldest names the page.
		i := slices.IndexFunc(page.Tasks, func(task tasks.Task) bool { return task.Status.Terminal() })
		page.Tasks = slices.Delete(page.Tasks, i, i+1)
		j := slices.IndexFunc(page.Tasks, func(task tasks.Task) bool { return task.Status.Terminal() })
		page.Next = page.Tasks[j].ID
	}
	return page, nil
}

// holdsProject selects the tasks that hold a reservation of their project. One
// that waits for a person to choose a path holds none, nor does it get one back
// until it is claimed again.
const holdsProject = `status IN ('running', 'cancelling', 'awaiting_approval', 'ready', 'paused')
	AND reason NOT IN ('` + tasks.PauseDecisionNeeded + `', '` + tasks.ReadyPathChosen + `')`

// Claim opens an attempt for the next task if a slot in 1..max_slots is free:
// the oldest eligible ready or queued task outside the local worker set. A
// queued task waits while a coordinator of its project has a due wake or an
// interrupted task of its project is unreconciled.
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
			AND (t.status = 'ready' AND t.reason <> ? OR (
				SELECT count(*) FROM tasks unfinished WHERE unfinished.project = t.project AND `+holdsProject+`
			) < COALESCE((SELECT max_parallel FROM project_dispatch_limits WHERE project = t.project), 1)
				-- While autonomy is paused no wake comes, so a due one holds nothing.
				AND ((SELECT autonomy_paused FROM hub_state) OR NOT EXISTS (SELECT 1 FROM tasks due INDEXED BY tasks_waiting
					WHERE due.status = 'waiting' AND due.reason = ? AND due.project = t.project))
				-- An unreconciled interruption holds its project.
				AND NOT EXISTS (SELECT 1 FROM tasks held INDEXED BY tasks_unreconciled
					WHERE held.status = 'interrupted' AND held.reconciled_at IS NULL AND held.project = t.project))
			ORDER BY t.id LIMIT 1`, append(args, tasks.ReadyPathChosen, storage.WakeDue)...))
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
			reason = CASE reason WHEN ? THEN '' ELSE reason END WHERE id = ?`, tasks.ReadyPathChosen, task.Seq); err != nil {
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
	if hold != storage.HoldAll && hold != storage.HoldProject {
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
// the project of an unreconciled interrupted task is held in Claim, and
// HoldAll also pauses dispatch.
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
	taskNum, err := parseID(taskPrefix, id)
	if err != nil {
		return err
	}
	return s.write(ctx, func(tx *sql.Tx) error {
		task, err := getTask(ctx, tx, taskNum)
		if err != nil {
			return err
		}
		switch task.Status {
		case tasks.Queued, tasks.Ready, tasks.Paused, tasks.Waiting:
			return s.finish(ctx, tx, task, 0, tasks.Cancelled, "cancel_requested", tasks.Delivery{}, storage.HoldAll)
		case tasks.AwaitingApproval:
			approval, err := pendingApproval(ctx, tx, taskNum)
			if err != nil {
				return err
			}
			return s.endApproval(ctx, tx, task, approval, tasks.ApprovalCancelledState, tasks.Cancelled, "cancel_requested")
		case tasks.Running:
			attemptNum, _ := parseID(attemptPrefix, task.AttemptID)
			if _, err := tx.ExecContext(ctx, "UPDATE tasks SET status = 'cancelling' WHERE id = ?", taskNum); err != nil {
				return err
			}
			return recordFields(ctx, tx, taskNum, attemptNum, task.Step, tasks.EventKind(tasks.Cancelling), map[string]string{"attempt_id": task.AttemptID}, s.nowMillis())
		default:
			return storage.Describe(storage.ErrConflict, "cannot cancel task %s in state %s", id, task.Status)
		}
	})
}

// Handle marks a failed, interrupted, or cancelled task handled and
// records the note as a handled event. Handling an already handled task
// replaces the note and records a new event.
func (s *Store) Handle(ctx context.Context, id, note string) error {
	taskNum, err := parseID(taskPrefix, id)
	if err != nil {
		return err
	}
	if note == "" || len(note) > tasks.MaxHandledNoteBytes {
		return fmt.Errorf("handled note must be 1 to %d bytes", tasks.MaxHandledNoteBytes)
	}
	return s.write(ctx, func(tx *sql.Tx) error {
		task, err := getTask(ctx, tx, taskNum)
		if err != nil {
			return err
		}
		if !task.Status.CanHandle() {
			return fmt.Errorf("%w: cannot mark task %s handled in state %s", storage.ErrConflict, id, task.Status)
		}
		return markHandled(ctx, tx, taskNum, task.Step, note, s.nowMillis())
	})
}

func markHandled(ctx context.Context, tx *sql.Tx, taskNum int64, step int, note string, now int64) error {
	if _, err := tx.ExecContext(ctx, "UPDATE tasks SET handled_at = ?, handled_note = ? WHERE id = ?", now, note, taskNum); err != nil {
		return err
	}
	return recordFields(ctx, tx, taskNum, 0, step, tasks.TaskHandled, map[string]string{"note": note}, now)
}

// Recover interrupts orphaned running or cancelling attempts and durably pauses dispatch.
// Call it only after taking the daemon lock.
func (s *Store) Recover(ctx context.Context) error {
	return s.writeIf(ctx, func(tx *sql.Tx) (bool, error) {
		return eachOrphan(ctx, tx, func(task tasks.Task, attemptNum int64) error {
			return s.finish(ctx, tx, task, attemptNum, tasks.Interrupted, "orphaned_attempt", tasks.Delivery{}, storage.HoldAll)
		})
	})
}

// ResumeOrphans readies orphaned running attempts at their step and cancels
// the cancelling ones. Call it only after taking the daemon lock and ending
// what the previous daemon left running.
func (s *Store) ResumeOrphans(ctx context.Context, limit int) error {
	return s.writeIf(ctx, func(tx *sql.Tx) (bool, error) {
		return eachOrphan(ctx, tx, func(task tasks.Task, attemptNum int64) error {
			if task.Status == tasks.Cancelling {
				return s.finish(ctx, tx, task, attemptNum, tasks.Cancelled, "cancel_requested", tasks.Delivery{}, storage.HoldAll)
			}
			var cuts int
			if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM events WHERE task_id = ? AND kind = ?
				AND json_extract(data, '$.orphaned') AND seq > (
					SELECT COALESCE(MAX(seq), 0) FROM events WHERE task_id = ? AND kind IN (?, ?, ?))`,
				task.Seq, tasks.Ready, task.Seq, tasks.StepCompleted, tasks.StepDecided, tasks.StepSkipped).Scan(&cuts); err != nil {
				return err
			}
			if cuts >= limit {
				reason := fmt.Sprintf("the daemon was killed %d times during this step", cuts+1)
				return s.finish(ctx, tx, task, attemptNum, tasks.Interrupted, reason, tasks.Delivery{}, storage.HoldProject)
			}
			return s.requeue(ctx, tx, task, attemptNum, true)
		})
	})
}

// eachOrphan calls end with every running or cancelling task and its open
// attempt, oldest first, and reports whether there was any.
func eachOrphan(ctx context.Context, tx *sql.Tx, end func(task tasks.Task, attemptNum int64) error) (bool, error) {
	rows, err := tx.QueryContext(ctx, `SELECT `+taskColumns+` `+taskFrom+` WHERE t.status IN ('running', 'cancelling') ORDER BY t.id`)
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
		attemptNum, err := parseID(attemptPrefix, task.AttemptID)
		if err != nil {
			return false, fmt.Errorf("orphaned task %s has no valid lease: %w", task.ID, err)
		}
		if err := end(task, attemptNum); err != nil {
			return false, err
		}
	}
	return len(found) > 0, nil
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

// Resume lifts the dispatch pause after the operator has reconciled the process and workspace.
func (s *Store) Resume(ctx context.Context) error {
	return s.writeIf(ctx, func(tx *sql.Tx) (bool, error) {
		now := s.nowMillis()
		result, err := tx.ExecContext(ctx, "UPDATE hub_state SET paused = 0, updated_at = ? WHERE paused = 1", now)
		if err != nil {
			return false, err
		}
		changed, err := result.RowsAffected()
		if err != nil || changed == 0 {
			return false, err
		}
		return true, record(ctx, tx, 0, 0, 0, tasks.HubResumed, nil, now)
	})
}

// Pause stops dispatch until Resume. Claims already granted keep running.
func (s *Store) Pause(ctx context.Context, source, reason string) error {
	return s.writeIf(ctx, func(tx *sql.Tx) (bool, error) {
		now := s.nowMillis()
		result, err := tx.ExecContext(ctx, "UPDATE hub_state SET paused = 1, updated_at = ? WHERE paused = 0", now)
		if err != nil {
			return false, err
		}
		changed, err := result.RowsAffected()
		if err != nil || changed == 0 {
			return false, err
		}
		return true, recordFields(ctx, tx, 0, 0, 0, tasks.HubPaused, map[string]string{"source": source, "reason": reason}, now)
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
		var taskNum int64
		var status tasks.Status
		if err := rows.Scan(&taskNum, &status); err != nil {
			return nil, err
		}
		result[formatID(taskPrefix, taskNum)] = status
	}
	return result, rows.Err()
}
