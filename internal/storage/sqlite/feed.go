package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
)

// EventsAfter returns committed events in global sequence order.
func (s *Store) EventsAfter(ctx context.Context, after int64, limit int, taskID string) ([]storage.FeedEvent, error) {
	query := `SELECT seq, task_id, kind, step, data, created_at FROM events WHERE seq > ?`
	args := []any{after}
	if taskID != "" {
		taskNum, err := parseID(taskPrefix, taskID)
		if err != nil {
			return nil, err
		}
		query += " AND task_id = ?"
		args = append(args, taskNum)
	}
	rows, err := s.readDB.QueryContext(ctx, query+" ORDER BY seq LIMIT ?", append(args, limit)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := make([]storage.FeedEvent, 0, min(max(limit, 0), 64))
	for rows.Next() {
		var event storage.FeedEvent
		var taskNum sql.NullInt64
		var data string
		var createdAt int64
		if err := rows.Scan(&event.Seq, &taskNum, &event.Kind, &event.Step, &data, &createdAt); err != nil {
			return nil, err
		}
		if taskNum.Valid {
			formatted := formatID(taskPrefix, taskNum.Int64)
			event.TaskID = &formatted
		}
		event.Data = json.RawMessage(data)
		event.At = time.UnixMilli(createdAt).UTC()
		result = append(result, event)
	}
	return result, rows.Err()
}

// Deliveries returns the last delivery event of each succeeded task that has one.
func (s *Store) Deliveries(ctx context.Context) (map[string]tasks.Event, error) {
	rows, err := s.readDB.QueryContext(ctx, `SELECT e.task_id, e.seq, e.kind, e.step, e.data, e.created_at
		FROM tasks t JOIN events e ON e.seq = (
			SELECT last.seq FROM events last INDEXED BY events_milestones
			WHERE last.task_id = t.id AND last.ephemeral = 0
			AND last.kind IN ('delivery_started', 'delivered', 'delivery_failed', 'handled')
			ORDER BY last.seq DESC LIMIT 1)
		WHERE t.status = 'succeeded' AND t.delivered_branch IS NOT NULL`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := map[string]tasks.Event{}
	for rows.Next() {
		var event tasks.Event
		var taskNum, createdAt int64
		var data string
		if err := rows.Scan(&taskNum, &event.Seq, &event.Kind, &event.Step, &data, &createdAt); err != nil {
			return nil, err
		}
		event.Data, event.At = json.RawMessage(data), time.UnixMilli(createdAt).UTC()
		result[formatID(taskPrefix, taskNum)] = event
	}
	return result, rows.Err()
}

// HubStatus reads queue and dispatch state in one SQLite snapshot.
// ActiveTasks lists slot holders in ascending slot order and is never nil.
// ActiveTask is the legacy single-task projection: the first slot holder,
// otherwise the oldest awaiting-approval or ready task. Held is sorted by
// project and never nil.
func (s *Store) HubStatus(ctx context.Context) (storage.HubStatus, error) {
	var status storage.HubStatus
	var activeTask sql.NullInt64
	var holders, pause, held string
	var autonomy bool
	var by, reason string
	err := s.readDB.QueryRowContext(ctx, `SELECT paused,
		COALESCE(
			(SELECT task_id FROM slots ORDER BY slot_id LIMIT 1),
			(SELECT id FROM tasks WHERE status IN ('awaiting_approval', 'ready') ORDER BY id LIMIT 1)
		),
		(SELECT COALESCE(json_group_array(task_id), '[]') FROM (SELECT task_id FROM slots ORDER BY slot_id)),
		max_slots,
		(SELECT COUNT(*) FROM tasks WHERE status = 'queued'), active_revision_id,
		CASE WHEN paused THEN COALESCE((SELECT data FROM events WHERE kind = 'hub_paused' ORDER BY seq DESC LIMIT 1), '{}') ELSE '{}' END,
		autonomy_paused, autonomy_by, autonomy_why,
		(SELECT COALESCE(json_group_array(json_object('project', project, 'id', id)), '[]') FROM (
			SELECT project, id FROM tasks INDEXED BY tasks_unreconciled
			WHERE status = 'interrupted' AND reconciled_at IS NULL ORDER BY project, id))
		FROM hub_state`).Scan(&status.Paused, &activeTask, &holders, &status.MaxSlots, &status.Queued, &status.Revision, &pause,
		&autonomy, &by, &reason, &held)
	if err != nil {
		return status, err
	}
	if autonomy {
		status.AutonomyPaused = &storage.Autonomy{By: by, Why: reason}
	}
	var why struct{ Source, Reason string }
	if err := json.Unmarshal([]byte(pause), &why); err != nil {
		return status, fmt.Errorf("decode pause event: %w", err)
	}
	status.PausedBy, status.PausedWhy = why.Source, why.Reason
	var ids []int64
	if err := json.Unmarshal([]byte(holders), &ids); err != nil {
		return status, fmt.Errorf("decode slot holders: %w", err)
	}
	status.ActiveTasks = make([]string, 0, len(ids))
	for _, id := range ids {
		status.ActiveTasks = append(status.ActiveTasks, formatID(taskPrefix, id))
	}
	if activeTask.Valid {
		formatted := formatID(taskPrefix, activeTask.Int64)
		status.ActiveTask = &formatted
	}
	var interrupted []struct {
		Project string
		ID      int64
	}
	if err := json.Unmarshal([]byte(held), &interrupted); err != nil {
		return status, fmt.Errorf("decode held projects: %w", err)
	}
	status.Held = []storage.HeldProject{}
	for _, task := range interrupted {
		if n := len(status.Held); n == 0 || status.Held[n-1].Project != task.Project {
			status.Held = append(status.Held, storage.HeldProject{Project: task.Project})
		}
		last := &status.Held[len(status.Held)-1]
		last.Tasks = append(last.Tasks, formatID(taskPrefix, task.ID))
	}
	return status, nil
}

// RecordAgentEvents appends one batch of observations for an active attempt.
func (s *Store) RecordAgentEvents(ctx context.Context, id, attempt string, events []tasks.Event) error {
	taskNum, err := parseID(taskPrefix, id)
	if err != nil {
		return err
	}
	attemptNum, err := parseID(attemptPrefix, attempt)
	if err != nil {
		return fmt.Errorf("%w: attempt does not own task %s", storage.ErrConflict, id)
	}
	return s.writeIf(ctx, func(tx *sql.Tx) (bool, error) {
		task, err := ownedTask(ctx, tx, taskNum, attemptNum)
		if err != nil {
			return false, err
		}
		now := s.nowMillis()
		for _, event := range events {
			limit := storage.MaxAgentEventBytes
			switch event.Kind {
			case tasks.BrokerCall, tasks.AgentMessage, tasks.AgentToolCall, tasks.AgentToolResult, tasks.AgentFileChange,
				tasks.AgentUsage, tasks.AgentError, tasks.AgentSession, tasks.AgentNote, tasks.AgentFollowUp, tasks.ArtifactPruned,
				tasks.MemberQueued, tasks.MemberAssigned, tasks.CheckQueued, tasks.CheckPassed, tasks.WorkspaceCreated:
			case tasks.FixAttemptStarted, tasks.ModelSelected, tasks.ModelFallback:
				if task.Status == tasks.Cancelling {
					return false, storage.ErrCancelRequested
				}
			case tasks.CheckFailed, tasks.FixAttemptCompleted:
				// Evidence includes artifact paths and a summary that can expand during JSON escaping.
				limit = maxEventDataBytes
			default:
				return false, fmt.Errorf("invalid agent event kind %q", event.Kind)
			}
			if len(event.Data) > limit || !json.Valid(event.Data) {
				return false, fmt.Errorf("agent event must contain valid JSON up to %d bytes", limit)
			}
			if err := record(ctx, tx, taskNum, attemptNum, event.Step, event.Kind, event.Data, now); err != nil {
				return false, err
			}
		}
		return len(events) > 0, nil
	})
}

// RecordTaskEvent appends an audit event on an existing task without changing task state.
// It accepts only the milestones the hub records outside an attempt.
func (s *Store) RecordTaskEvent(ctx context.Context, id string, event tasks.Event) error {
	taskNum, err := parseID(taskPrefix, id)
	if err != nil {
		return err
	}
	return s.writeIf(ctx, func(tx *sql.Tx) (bool, error) {
		if _, err := getTask(ctx, tx, taskNum); err != nil {
			return false, err
		}
		switch event.Kind {
		case tasks.ArtifactPruned, tasks.PartialWorkSaved, tasks.ApprovalAuto, tasks.ApprovalForced,
			tasks.BudgetExhausted, tasks.RailBlockedAdmission,
			tasks.DeliveryStarted, tasks.Delivered, tasks.DeliveryFailed, tasks.TaskHandled:
		default:
			return false, fmt.Errorf("invalid task event kind %q", event.Kind)
		}
		if len(event.Data) > storage.MaxAgentEventBytes || !json.Valid(event.Data) {
			return false, fmt.Errorf("task event must contain valid JSON up to %d bytes", storage.MaxAgentEventBytes)
		}
		return true, record(ctx, tx, taskNum, 0, event.Step, event.Kind, event.Data, s.nowMillis())
	})
}

const pruneDeleteChunk = 500

type eventsPrunedData struct {
	Scope         string `json:"scope"`
	EventsDeleted int64  `json:"events_deleted"`
	Bytes         int64  `json:"bytes"`
	Reason        string `json:"reason"`
}

// PruneEvents deletes ephemeral events belonging to succeeded, failed, or
// cancelled tasks using the same age and byte-budget rules as artifact pruning.
// When rows are deleted (and DryRun is false), it records one summary milestone
// event with kind artifact_pruned and runs PRAGMA incremental_vacuum.
func (s *Store) PruneEvents(ctx context.Context, opts storage.EventPruneOptions) (int64, error) {
	if opts.OlderThan < 0 {
		return 0, errors.New("older_than must not be negative")
	}
	if opts.MaxBytes < 0 {
		return 0, errors.New("max_bytes must not be negative")
	}
	if opts.OlderThan == 0 && opts.MaxBytes == 0 {
		return 0, nil
	}

	var deletedCount int64
	err := s.writeIf(ctx, func(tx *sql.Tx) (bool, error) {
		var remaining int64
		if err := tx.QueryRowContext(ctx, `SELECT COALESCE(SUM(octet_length(data)), 0) FROM events WHERE ephemeral = 1`).Scan(&remaining); err != nil {
			return false, err
		}
		rows, err := tx.QueryContext(ctx, `SELECT e.seq, e.created_at, octet_length(e.data)
			FROM events e
			JOIN tasks t ON t.id = e.task_id
			WHERE e.ephemeral = 1 AND t.status IN ('succeeded', 'failed', 'cancelled', 'rejected')
			ORDER BY e.created_at, e.seq`)
		if err != nil {
			return false, err
		}
		type candidate struct {
			seq       int64
			createdAt int64
			size      int64
		}
		var kept []candidate
		var selectedSeqs []int64
		var selectedBytes int64
		var byAge, byBudget bool
		nowMillis := s.nowMillis()
		olderThanMillis := opts.OlderThan.Milliseconds()
		for rows.Next() {
			var c candidate
			if err := rows.Scan(&c.seq, &c.createdAt, &c.size); err != nil {
				rows.Close()
				return false, err
			}
			if opts.OlderThan > 0 && nowMillis-c.createdAt > olderThanMillis {
				selectedSeqs = append(selectedSeqs, c.seq)
				selectedBytes += c.size
				remaining -= c.size
				byAge = true
			} else {
				kept = append(kept, c)
			}
		}
		if err := rows.Close(); err != nil {
			return false, err
		}
		if err := rows.Err(); err != nil {
			return false, err
		}
		if opts.MaxBytes > 0 && remaining > opts.MaxBytes {
			for _, c := range kept {
				if remaining <= opts.MaxBytes {
					break
				}
				selectedSeqs = append(selectedSeqs, c.seq)
				selectedBytes += c.size
				remaining -= c.size
				byBudget = true
			}
		}
		if len(selectedSeqs) == 0 {
			return false, nil
		}
		deletedCount = int64(len(selectedSeqs))
		if opts.DryRun {
			return false, nil
		}
		for start := 0; start < len(selectedSeqs); start += pruneDeleteChunk {
			end := min(start+pruneDeleteChunk, len(selectedSeqs))
			chunk := selectedSeqs[start:end]
			placeholders := strings.Repeat("?,", len(chunk)-1) + "?"
			args := make([]any, len(chunk))
			for i, seq := range chunk {
				args[i] = seq
			}
			if _, err := tx.ExecContext(ctx, `DELETE FROM events WHERE seq IN (`+placeholders+`)`, args...); err != nil {
				return false, err
			}
		}
		reason := "max_bytes"
		if byAge && byBudget {
			reason = "older_than+max_bytes"
		} else if byAge {
			reason = "older_than"
		}
		payload, err := json.Marshal(eventsPrunedData{
			Scope:         "events",
			EventsDeleted: deletedCount,
			Bytes:         selectedBytes,
			Reason:        reason,
		})
		if err != nil {
			return false, err
		}
		if err := record(ctx, tx, 0, 0, 0, tasks.ArtifactPruned, payload, nowMillis); err != nil {
			return false, err
		}
		return true, nil
	})
	if err != nil {
		return 0, err
	}
	if !opts.DryRun && deletedCount > 0 {
		// incremental_vacuum must run outside a write transaction.
		if _, err := s.db.ExecContext(ctx, "PRAGMA incremental_vacuum"); err != nil {
			return deletedCount, fmt.Errorf("incremental vacuum: %w", err)
		}
	}
	return deletedCount, nil
}
