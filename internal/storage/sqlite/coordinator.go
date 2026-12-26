package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

// Mailbox entry bounds. An entry is a summary, never a transcript.
const (
	maxMailboxFindingsBytes = 600
	maxMailboxReasonBytes   = 300
)

// mailboxEntry is the data of a mailbox event on a parent task.
// JSON tags define the canonical bytes of the event and of the coordinator digest.
type mailboxEntry struct {
	Child      string `json:"child"`
	Kind       string `json:"kind"`
	Status     string `json:"status"`
	Workflow   string `json:"workflow"`
	BoardID    string `json:"board_id,omitempty"`
	Verdict    string `json:"verdict,omitempty"`
	Findings   string `json:"findings,omitempty"`
	OutOfScope string `json:"out_of_scope,omitempty"`
	Decision   string `json:"decision,omitempty"`
	Delivery   string `json:"delivery,omitempty"`
	Reason     string `json:"reason,omitempty"`
	Tokens     *int64 `json:"tokens,omitempty"`
}

// sentByStep selects the children c that a workflow step admitted: their first
// event says whether that step waits for them. A coordinator waits for one only
// after asking for it too, which sets parent_mailbox.
const sentByStep = `EXISTS (SELECT 1 FROM events q WHERE q.task_id = c.id AND q.kind = 'queued' AND q.ephemeral = 0
	AND json_type(q.data, '$.wait_for_child') IS NOT NULL)`

// postMailbox records a child's transition on its parent in the caller's
// transaction. Only a waiting parent, or the parent of a child launched by a
// wake step, consumes mailbox entries; other parents get none, and a child that a
// workflow step sent posts nothing unless a coordinator asked for it as well.
func postMailbox(ctx context.Context, tx *sql.Tx, child tasks.Task, kind string, status tasks.Status, reason, decision string, delivery tasks.Delivery, at int64) error {
	if child.ParentID == "" {
		return nil
	}
	parentNum, err := parseID(taskPrefix, child.ParentID)
	if err != nil {
		return err
	}
	var parentStatus tasks.Status
	var parentStep int
	var flagged, sent bool
	if err := tx.QueryRowContext(ctx, `SELECT p.status, p.step, c.parent_mailbox, `+sentByStep+` FROM tasks c JOIN tasks p ON p.id = c.parent_task_id
		WHERE c.id = ?`, child.Seq).Scan(&parentStatus, &parentStep, &flagged, &sent); err != nil {
		return findError(err)
	}
	if parentStatus.Terminal() || (!flagged && (sent || parentStatus != tasks.Waiting)) {
		return nil
	}
	entry := mailboxEntry{Child: child.ID, Kind: kind, Status: string(status), Workflow: child.Workflow,
		Decision: decision, Delivery: delivery.Branch, Reason: clipUTF8(reason, maxMailboxReasonBytes)}
	var inputs map[string]any
	if json.Unmarshal(child.Inputs, &inputs) == nil {
		board, _ := inputs["board_id"].(string)
		entry.BoardID = clipUTF8(board, 128)
	}
	if err := readHandoffSummary(ctx, tx, child.Seq, &entry); err != nil {
		return err
	}
	if entry.Decision == "" && status.Terminal() {
		// A final entry repeats the latest decision, so each child's newest
		// entry is enough for the coordinator digest.
		if err := tx.QueryRowContext(ctx, `SELECT state FROM approvals INDEXED BY approvals_gate WHERE task_id = ?
			AND state IN ('approved', 'rejected', 'changes_requested') ORDER BY id DESC LIMIT 1`, child.Seq).Scan(&entry.Decision); err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
	}
	if kind == workflows.MailboxChildFinished && status == tasks.Succeeded && entry.OutOfScope != "" {
		entry.Kind = workflows.MailboxOutOfScope
	}
	var tokens sql.NullInt64
	if err := tx.QueryRowContext(ctx, `SELECT SUM(COALESCE(tokens_in, 0) + COALESCE(tokens_out, 0)) FROM step_usage
		WHERE task_id = ? AND (tokens_in IS NOT NULL OR tokens_out IS NOT NULL)`, child.Seq).Scan(&tokens); err != nil {
		return err
	}
	entry.Tokens = nullable(tokens)
	data, err := json.Marshal(entry)
	if err != nil {
		return err
	}
	return record(ctx, tx, parentNum, 0, parentStep, tasks.Mailbox, data, at)
}

// readHandoffSummary copies the verdict, findings, and out-of-scope notes of
// the child's latest typed handoffs into entry.
func readHandoffSummary(ctx context.Context, tx *sql.Tx, childNum int64, entry *mailboxEntry) error {
	rows, err := tx.QueryContext(ctx, `SELECT data FROM events WHERE task_id = ? AND kind = ? AND ephemeral = 0 ORDER BY seq DESC`,
		childNum, tasks.StepCompleted)
	if err != nil {
		return err
	}
	defer rows.Close()
	for (entry.Verdict == "" || entry.OutOfScope == "") && rows.Next() {
		var data string
		if err := rows.Scan(&data); err != nil {
			return err
		}
		var evidence workflows.StepEvidence
		if json.Unmarshal([]byte(data), &evidence) != nil || !evidence.Handoff {
			continue
		}
		var fields map[string]any
		if json.Unmarshal([]byte(evidence.Output), &fields) != nil {
			continue
		}
		if verdict, ok := fields["verdict"].(string); ok && entry.Verdict == "" {
			entry.Verdict = clipUTF8(verdict, 64)
			findings, _ := fields["findings"].(string)
			if findings == "" {
				findings, _ = fields["summary"].(string)
			}
			entry.Findings = clipUTF8(findings, maxMailboxFindingsBytes)
		}
		if note, ok := fields["out_of_scope"].(string); ok && strings.TrimSpace(note) != "" && entry.OutOfScope == "" {
			entry.OutOfScope = clipUTF8(note, maxMailboxFindingsBytes)
		}
	}
	return rows.Err()
}

// terminalMailboxKind classifies a child's final status.
func terminalMailboxKind(status tasks.Status, reason string) string {
	switch {
	case status == tasks.Failed && strings.HasPrefix(reason, "check_failed_out_of_scope"):
		return workflows.MailboxOutOfScope
	case status == tasks.Failed || status == tasks.Interrupted || status == tasks.TaskRejected:
		return workflows.MailboxChildFailed
	default:
		return workflows.MailboxChildFinished
	}
}

func clipUTF8(s string, limit int) string {
	if len(s) <= limit {
		return s
	}
	const marker = "…"
	cut := limit - len(marker)
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + marker
}

// Park closes the running attempt of a coordinator and moves its task to
// waiting. The step cursor stays in place.
func (s *Store) Park(ctx context.Context, id, attempt string, handoff json.RawMessage, usage ...storage.StepUsage) error {
	return s.park(ctx, id, attempt, "", handoff, usage...)
}

// ParkSend gives up the running attempt until the selected children finish
// or until autonomy permits the rest of the batch to be sent.
func (s *Store) ParkSend(ctx context.Context, id, attempt string, sent []string, usage ...storage.StepUsage) error {
	reason := "waiting to resume sending work"
	if sent != nil {
		reason = "waiting for workflow tasks " + strings.Join(sent, ", ")
	}
	data, err := json.Marshal(struct {
		Tasks []string `json:"tasks"`
	}{sent})
	if err != nil {
		return err
	}
	return s.park(ctx, id, attempt, reason, data, usage...)
}

func (s *Store) park(ctx context.Context, id, attempt, reason string, handoff json.RawMessage, usage ...storage.StepUsage) error {
	if !json.Valid(handoff) {
		return errors.New("park handoff must be valid JSON")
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
		if task.Status != tasks.Running {
			return fmt.Errorf("%w: task %s is %s", storage.ErrConflict, id, task.Status)
		}
		for _, u := range usage {
			if err := insertStepUsage(ctx, tx, taskNum, attemptNum, u); err != nil {
				return err
			}
		}
		now := s.nowMillis()
		if _, err := tx.ExecContext(ctx, "DELETE FROM slots WHERE task_id = ?", taskNum); err != nil {
			return err
		}
		if err := closeAttempt(ctx, tx, attemptNum, tasks.Waiting, now); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "UPDATE tasks SET status = 'waiting', reason = ?, provider_session = NULL WHERE id = ?", reason, taskNum); err != nil {
			return err
		}
		data, err := json.Marshal(struct {
			AttemptID string          `json:"attempt_id"`
			Handoff   json.RawMessage `json:"handoff"`
		}{attempt, handoff})
		if err != nil {
			return err
		}
		return record(ctx, tx, taskNum, attemptNum, task.Step, tasks.EventKind(tasks.Waiting), data, now)
	})
}

// DueWakes returns every waiting task with its unconsumed mailbox, oldest
// first, read in one transaction so the open-children count and the mailbox
// agree.
func (s *Store) DueWakes(ctx context.Context) ([]storage.WaitingTask, error) {
	tx, err := s.readDB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	rows, err := tx.QueryContext(ctx, "SELECT "+taskColumns+" FROM tasks t INDEXED BY tasks_waiting LEFT JOIN slots sl ON sl.task_id = t.id WHERE t.status = 'waiting' ORDER BY t.id")
	if err != nil {
		return nil, err
	}
	var waiting []storage.WaitingTask
	for rows.Next() {
		task, err := scanTask(rows)
		if err != nil {
			rows.Close()
			return nil, err
		}
		waiting = append(waiting, storage.WaitingTask{Task: task})
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()
	for i := range waiting {
		if err := mailboxState(ctx, tx, &waiting[i]); err != nil {
			return nil, err
		}
	}
	return waiting, nil
}

// mailboxQueryer is a transaction or database that reads mailbox state.
type mailboxQueryer interface {
	taskQueryer
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

// Milestone kinds are always stored with ephemeral = 0 (see isEphemeral), so
// these queries filter on it to read through the partial index
// events_milestones instead of walking the task's whole transcript.
const (
	mailboxCountsQuery = `SELECT
		(SELECT COUNT(*) FROM events WHERE task_id = ?1 AND kind = ?2 AND step = ?3 AND ephemeral = 0),
		COALESCE((SELECT MAX(json_extract(data, '$.through_seq')) FROM events WHERE task_id = ?1 AND kind = ?2 AND ephemeral = 0), 0),
		(SELECT COUNT(*) FROM tasks c INDEXED BY tasks_parent WHERE c.parent_task_id = ?1 AND c.finished_at IS NULL AND (c.parent_mailbox = 1 OR NOT ` + sentByStep + `))`
	mailboxUnreadQuery = `SELECT seq, COALESCE(json_extract(data, '$.kind'), ''), created_at FROM events
		WHERE task_id = ? AND kind = ? AND seq > ? AND ephemeral = 0 ORDER BY seq`
	mailboxRoundEventsQuery = `SELECT data FROM events WHERE task_id = ? AND kind = ? AND seq > ? AND seq <= ? AND ephemeral = 0 ORDER BY seq`
	mailboxRoundLatestQuery = `SELECT data FROM events WHERE seq IN (SELECT MAX(seq) FROM events
		WHERE task_id = ? AND kind = ? AND seq <= ? AND ephemeral = 0 GROUP BY json_extract(data, '$.child')) ORDER BY seq`
	wakeCountQuery = "SELECT COUNT(*) FROM events WHERE task_id = ? AND kind = ? AND step = ? AND ephemeral = 0"
)

func mailboxState(ctx context.Context, q mailboxQueryer, w *storage.WaitingTask) error {
	var consumed int64
	if err := q.QueryRowContext(ctx, mailboxCountsQuery,
		w.Seq, tasks.CoordinatorWoken, w.Step).Scan(&w.Wakes, &consumed, &w.OpenChildren); err != nil {
		return err
	}
	rows, err := q.QueryContext(ctx, mailboxUnreadQuery, w.Seq, tasks.Mailbox, consumed)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var event storage.MailboxEvent
		var at int64
		if err := rows.Scan(&event.Seq, &event.Kind, &at); err != nil {
			return err
		}
		event.At = time.UnixMilli(at).UTC()
		w.Mailbox = append(w.Mailbox, event)
	}
	return rows.Err()
}

// MailboxRound reads the mailbox entries one wake consumed, those with a
// sequence in (after, through], and the latest entry of each child through
// that wake. Earlier entries are never loaded.
func (s *Store) MailboxRound(ctx context.Context, id string, after, through int64) (storage.MailboxRound, error) {
	var round storage.MailboxRound
	taskNum, err := parseID(taskPrefix, id)
	if err != nil {
		return round, err
	}
	tx, err := s.readDB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return round, err
	}
	defer tx.Rollback()
	read := func(query string, args ...any) ([]json.RawMessage, error) {
		rows, err := tx.QueryContext(ctx, query, args...)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		out := []json.RawMessage{}
		for rows.Next() {
			var data string
			if err := rows.Scan(&data); err != nil {
				return nil, err
			}
			out = append(out, json.RawMessage(data))
		}
		return out, rows.Err()
	}
	if round.Events, err = read(mailboxRoundEventsQuery,
		taskNum, tasks.Mailbox, after, through); err != nil {
		return round, err
	}
	round.Latest, err = read(mailboxRoundLatestQuery, taskNum, tasks.Mailbox, through)
	return round, err
}

// Wake readies a waiting task unless its step's wake budget is spent or its
// project has no free reservation. A deferred wake only marks the task with
// WakeDue, so the ready coordinator never exceeds max_parallel and Claim
// holds the project's queued tasks until the wake commits.
func (s *Store) Wake(ctx context.Context, id string, throughSeq int64, limit int) error {
	return s.wake(ctx, id, throughSeq, limit, false)
}

// WakeSend readies a workflow step with the same project reservation as a
// coordinator, without counting a wake or marking any mailbox entries read.
func (s *Store) WakeSend(ctx context.Context, id string) error {
	return s.wake(ctx, id, 0, 0, true)
}

func (s *Store) wake(ctx context.Context, id string, throughSeq int64, limit int, sending bool) error {
	taskNum, err := parseID(taskPrefix, id)
	if err != nil {
		return err
	}
	spent, deferred := false, false
	err = s.writeIf(ctx, func(tx *sql.Tx) (bool, error) {
		task, err := getTask(ctx, tx, taskNum)
		if err != nil {
			return false, err
		}
		if task.Status != tasks.Waiting {
			return false, fmt.Errorf("%w: task %s is %s, not waiting", storage.ErrConflict, id, task.Status)
		}
		if err := checkAutonomy(ctx, tx); err != nil {
			return false, err
		}
		var used int
		if !sending {
			if err := tx.QueryRowContext(ctx, wakeCountQuery,
				taskNum, tasks.CoordinatorWoken, task.Step).Scan(&used); err != nil {
				return false, err
			}
		}
		now := s.nowMillis()
		if !sending && used >= limit {
			spent = true
			if task.Reason == storage.WakeBudgetSpent {
				return false, nil
			}
			if _, err := tx.ExecContext(ctx, "UPDATE tasks SET reason = ? WHERE id = ?", storage.WakeBudgetSpent, taskNum); err != nil {
				return false, err
			}
			data, err := json.Marshal(struct {
				Wakes int `json:"wakes"`
				Limit int `json:"max_wakes"`
			}{used, limit})
			if err != nil {
				return false, err
			}
			return true, record(ctx, tx, taskNum, 0, task.Step, tasks.CoordinatorBudgetSpent, data, now)
		}
		var full bool
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) >= COALESCE((SELECT max_parallel FROM project_dispatch_limits WHERE project = ?1), 1)
			FROM tasks INDEXED BY tasks_open_by_project WHERE project = ?1 AND `+holdsProject, task.Project).Scan(&full); err != nil {
			return false, err
		}
		if full {
			// The due wake reserves the next free place: queued tasks of the
			// project wait behind it, so it never waits for the whole queue.
			deferred = true
			reason := storage.WakeDue
			if sending {
				reason = storage.SendWakeDue + strings.TrimPrefix(task.Reason, storage.SendWakeDue)
			}
			if task.Reason == reason {
				return false, nil
			}
			_, err := tx.ExecContext(ctx, "UPDATE tasks SET reason = ? WHERE id = ?", reason, taskNum)
			return err == nil, err
		}
		if _, err := tx.ExecContext(ctx, "UPDATE tasks SET status = 'ready', reason = '' WHERE id = ?", taskNum); err != nil {
			return false, err
		}
		if sending {
			return true, recordFields(ctx, tx, taskNum, 0, task.Step, tasks.EventKind(tasks.Ready), map[string]string{"reason": "workflow_send_ready"}, now)
		}
		data, err := json.Marshal(struct {
			ThroughSeq int64 `json:"through_seq"`
			N          int   `json:"n"`
		}{throughSeq, used + 1})
		if err != nil {
			return false, err
		}
		if err := record(ctx, tx, taskNum, 0, task.Step, tasks.CoordinatorWoken, data, now); err != nil {
			return false, err
		}
		return true, recordFields(ctx, tx, taskNum, 0, task.Step, tasks.EventKind(tasks.Ready), map[string]string{"reason": string(tasks.CoordinatorWoken)}, now)
	})
	switch {
	case err == nil && spent:
		return storage.ErrWakeLimit
	case err == nil && deferred:
		return storage.ErrWakeDeferred
	}
	return err
}

// EndWaiting ends a waiting task with a final status and optional delivery,
// and with hold if it is interrupted. It refuses to end a task as succeeded
// while it has open children or unread mailbox entries.
func (s *Store) EndWaiting(ctx context.Context, id string, status tasks.Status, reason string, delivery tasks.Delivery, hold storage.Hold) error {
	if !tasks.CanTransition(tasks.Waiting, status) || !status.Terminal() {
		return fmt.Errorf("%w: a waiting task cannot end as %s", storage.ErrConflict, status)
	}
	taskNum, err := parseID(taskPrefix, id)
	if err != nil {
		return err
	}
	return s.write(ctx, func(tx *sql.Tx) error {
		task, err := getTask(ctx, tx, taskNum)
		if err != nil {
			return err
		}
		if task.Status != tasks.Waiting {
			return fmt.Errorf("%w: task %s is %s, not waiting", storage.ErrConflict, id, task.Status)
		}
		if status == tasks.Succeeded {
			// An idle coordinator ends only if nothing reached it since the hub looked.
			w := storage.WaitingTask{Task: task}
			if err := mailboxState(ctx, tx, &w); err != nil {
				return err
			}
			if w.OpenChildren > 0 || len(w.Mailbox) > 0 {
				return fmt.Errorf("%w: task %s has open children or unread mailbox entries", storage.ErrConflict, id)
			}
		}
		return s.finish(ctx, tx, task, 0, status, reason, delivery, hold)
	})
}
