package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"time"

	"github.com/NNull13/GoWorkerAI/internal/storage"
	"github.com/NNull13/GoWorkerAI/internal/tasks"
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

// HubStatus reads queue and dispatch state in one SQLite snapshot.
func (s *Store) HubStatus(ctx context.Context) (storage.HubStatus, error) {
	var status storage.HubStatus
	var activeTask sql.NullInt64
	err := s.readDB.QueryRowContext(ctx, `SELECT paused,
		COALESCE(
			(SELECT task_id FROM slots ORDER BY slot_id LIMIT 1),
			(SELECT id FROM tasks WHERE status IN ('awaiting_approval', 'ready') ORDER BY id LIMIT 1)
		),
		(SELECT COUNT(*) FROM tasks WHERE status = 'queued'), active_revision_id
		FROM hub_state`).Scan(&status.Paused, &activeTask, &status.Queued, &status.Revision)
	if activeTask.Valid {
		formatted := formatID(taskPrefix, activeTask.Int64)
		status.ActiveTask = &formatted
	}
	return status, err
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
				tasks.AgentUsage, tasks.AgentError, tasks.AgentSession, tasks.AgentNote, tasks.AgentFollowUp, tasks.ArtifactPruned:
			case tasks.FixAttemptStarted:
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
// Only ArtifactPruned is accepted; it records retention deletions on terminal tasks
// that no longer hold an active attempt.
func (s *Store) RecordTaskEvent(ctx context.Context, id string, event tasks.Event) error {
	taskNum, err := parseID(taskPrefix, id)
	if err != nil {
		return err
	}
	return s.writeIf(ctx, func(tx *sql.Tx) (bool, error) {
		if _, err := getTask(ctx, tx, taskNum); err != nil {
			return false, err
		}
		if event.Kind != tasks.ArtifactPruned {
			return false, fmt.Errorf("invalid task event kind %q", event.Kind)
		}
		if len(event.Data) > storage.MaxAgentEventBytes || !json.Valid(event.Data) {
			return false, fmt.Errorf("task event must contain valid JSON up to %d bytes", storage.MaxAgentEventBytes)
		}
		return true, record(ctx, tx, taskNum, 0, event.Step, event.Kind, event.Data, s.nowMillis())
	})
}
