package sqlite

import (
	"cmp"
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

const taskColumns = `t.id, t.revision_id, t.workflow, t.project, t.inputs, t.status, t.step, COALESCE(sl.attempt_id, 0), t.reason, t.delivered_branch, t.delivered_commit, t.resume_at, COALESCE(t.provider_session, ''), COALESCE(t.revise_session, ''), t.source, COALESCE(t.parent_task_id, 0), COALESCE(t.base_task_id, 0), t.acceptance, t.handled_at, COALESCE(t.handled_note, '')`

const taskFrom = `FROM tasks t LEFT JOIN slots sl ON sl.task_id = t.id`

const taskReturning = `id, revision_id, workflow, project, inputs, status, step, 0, reason, delivered_branch, delivered_commit, resume_at, COALESCE(provider_session, ''), COALESCE(revise_session, ''), source, COALESCE(parent_task_id, 0), COALESCE(base_task_id, 0), acceptance, handled_at, COALESCE(handled_note, '')`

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
// A coordinator that asks for a child it already has waits for it from then on.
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
			if !request.Mailbox || task.ParentID != request.ParentTaskID {
				return false, nil
			}
			result, err := tx.ExecContext(ctx, "UPDATE tasks SET parent_mailbox = 1 WHERE id = ? AND parent_mailbox = 0", task.Seq)
			if err != nil {
				return false, err
			}
			linked, err := result.RowsAffected()
			return linked > 0, err
		}
		if !errors.Is(err, storage.ErrNotFound) {
			return false, err
		}
		// A step that sends work recorded the revision of all its tasks before the first.
		if request.ParentAttempt == "" {
			if err := requireActive(ctx, tx, revision); err != nil {
				return false, err
			}
		}
		if request.Branch != nil {
			if !tasks.IsParallelWorkflow(request.Workflow) || request.ParentAttempt == "" {
				return false, errors.New("parallel branch requires a running parent")
			}
			parentID, err := parseID(taskPrefix, request.ParentTaskID)
			if err != nil {
				return false, err
			}
			parent, err := getTask(ctx, tx, parentID)
			if err != nil {
				return false, err
			}
			if parent.Revision != revision || parent.Project != request.Project {
				return false, fmt.Errorf("%w: parallel branch must use the parent revision and project", storage.ErrConflict)
			}
		}
		source := cmp.Or(request.Source, "operator")
		parent, err := admitParent(ctx, tx, request)
		if err != nil {
			return false, err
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
			(revision_id, workflow, project, inputs, request_key, signature, source, parent_task_id, parent_mailbox, base_task_id, acceptance, created_at)
			VALUES (?, ?, ?, ?, NULLIF(?, ''), ?, ?, ?, ?, ?, ?, ?)
			RETURNING `+taskReturning, revision, request.Workflow, request.Project, string(inputs), request.Key, request.Signature, source, parent,
			request.Mailbox && parent != nil, base, request.Acceptance, now))
		if err != nil {
			return false, err
		}
		var queued json.RawMessage
		if request.ParentAttempt != "" || request.Resolve != nil {
			queued, err = json.Marshal(struct {
				Wait    bool                      `json:"wait_for_child"`
				Branch  *tasks.BranchStart        `json:"branch_start,omitempty"`
				Resolve *tasks.ConflictResolution `json:"resolve,omitempty"`
			}{request.WaitForChild, request.Branch, request.Resolve})
			if err != nil {
				return false, err
			}
		}
		if err := record(ctx, tx, task.Seq, 0, task.Step, tasks.EventKind(tasks.Queued), queued, now); err != nil {
			return false, err
		}
		if request.HoldStart {
			if err := holdStart(ctx, tx, &task, now); err != nil {
				return false, err
			}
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

// requireActive fails unless revision is the active configuration.
func requireActive(ctx context.Context, tx *sql.Tx, revision string) error {
	var active sql.NullString
	if err := tx.QueryRowContext(ctx, "SELECT active_revision_id FROM hub_state").Scan(&active); err != nil {
		return err
	}
	if !active.Valid {
		return fmt.Errorf("%w: no active configuration", storage.ErrNotFound)
	}
	if active.String != revision {
		return fmt.Errorf("%w: active revision changed", storage.ErrConflict)
	}
	return nil
}

// followUpsQuery counts the tasks launched for the objective of a task. Parallel
// branches are part of the task that opened them: they do not count, and what
// they launch does.
const followUpsQuery = `WITH objective(id) AS (
		SELECT CASE WHEN workflow GLOB 'parallel/*' THEN parent_task_id ELSE id END FROM tasks WHERE id = ?1),
	senders(id) AS (
		SELECT id FROM objective
		UNION ALL
		SELECT b.id FROM objective o CROSS JOIN tasks b INDEXED BY tasks_parent ON b.parent_task_id = o.id WHERE b.workflow GLOB 'parallel/*')
	SELECT COUNT(*) FROM senders s CROSS JOIN tasks c INDEXED BY tasks_parent ON c.parent_task_id = s.id WHERE c.workflow NOT GLOB 'parallel/*'`

// admitParent returns the row of the parent task, or nil without one. It fails
// when as many tasks as the request allows were launched for its objective.
func admitParent(ctx context.Context, tx *sql.Tx, request storage.Request) (any, error) {
	if request.ParentTaskID == "" {
		return nil, nil
	}
	parentID, err := parseID(taskPrefix, request.ParentTaskID)
	if err != nil {
		return nil, err
	}
	if request.ParentAttempt != "" {
		attempt, err := parseID(attemptPrefix, request.ParentAttempt)
		if err != nil {
			return nil, err
		}
		parent, err := ownedTask(ctx, tx, parentID, attempt)
		if err != nil {
			return nil, err
		}
		if parent.Status == tasks.Cancelling {
			return nil, storage.ErrCancelRequested
		}
		if parent.Status != tasks.Running {
			return nil, fmt.Errorf("%w: parent task is %s", storage.ErrConflict, parent.Status)
		}
		if err := checkAutonomy(ctx, tx); err != nil {
			return nil, err
		}
	}
	if request.FollowUpLimit <= 0 {
		return parentID, nil
	}
	var count int
	if err := tx.QueryRowContext(ctx, followUpsQuery, parentID).Scan(&count); err != nil {
		return nil, err
	}
	if count >= request.FollowUpLimit {
		return nil, storage.ErrFollowUpLimit
	}
	return parentID, nil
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
		&task.ReviseSession, &task.Source, &parentNum, &baseNum, &task.Acceptance, &handledAt, &task.HandledNote}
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
			AND newer.parent_task_id IS t.parent_task_id AND newer.base_task_id IS t.base_task_id AND newer.acceptance = t.acceptance AND json(newer.inputs) = json(t.inputs))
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
		// The parent of a parallel branch says what to do about its failure.
		task.Superseded = superseded || task.Status == tasks.Failed && tasks.IsParallelWorkflow(task.Workflow)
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
			return s.endApproval(ctx, tx, task, approval, tasks.ApprovalCancelledState, tasks.Cancelled, "cancel_requested", tasks.ActionAnswer{})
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
