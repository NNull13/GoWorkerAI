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
		query += " AND task_id = ?"
		args = append(args, taskID)
	}
	rows, err := s.readDB.QueryContext(ctx, query+" ORDER BY seq LIMIT ?", append(args, limit)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := make([]storage.FeedEvent, 0, min(max(limit, 0), 64))
	for rows.Next() {
		var event storage.FeedEvent
		var createdAt int64
		if err := rows.Scan(&event.Seq, &event.TaskID, &event.Kind, &event.Step, &event.Data, &createdAt); err != nil {
			return nil, err
		}
		event.At = time.Unix(0, createdAt).UTC()
		result = append(result, event)
	}
	return result, rows.Err()
}

// HubStatus reads queue and dispatch state in one SQLite snapshot.
func (s *Store) HubStatus(ctx context.Context) (storage.HubStatus, error) {
	var status storage.HubStatus
	err := s.readDB.QueryRowContext(ctx, `SELECT paused,
		(SELECT id FROM tasks WHERE status IN ('running', 'cancelling', 'awaiting_approval', 'ready')
			ORDER BY status IN ('running', 'cancelling') DESC, seq LIMIT 1),
		(SELECT COUNT(*) FROM tasks WHERE status = 'queued'), revision
		FROM hub`).Scan(&status.Paused, &status.ActiveTask, &status.Queued, &status.Revision)
	return status, err
}

// RecordAgentEvents appends one batch of observations for an active attempt.
func (s *Store) RecordAgentEvents(ctx context.Context, id, attempt string, events []tasks.Event) error {
	return s.writeIf(ctx, func(tx *sql.Tx) (bool, error) {
		task, err := ownedTask(ctx, tx, id, attempt)
		if err != nil {
			return false, err
		}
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
				limit = 64 << 10
			default:
				return false, fmt.Errorf("invalid agent event kind %q", event.Kind)
			}
			if len(event.Data) > limit || !json.Valid(event.Data) {
				return false, fmt.Errorf("agent event must contain valid JSON up to %d bytes", limit)
			}
			task.Step = event.Step
			if err := record(ctx, tx, task, event.Kind, event.Data); err != nil {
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
	return s.writeIf(ctx, func(tx *sql.Tx) (bool, error) {
		task, err := getTask(ctx, tx, id)
		if err != nil {
			return false, err
		}
		if event.Kind != tasks.ArtifactPruned {
			return false, fmt.Errorf("invalid task event kind %q", event.Kind)
		}
		if len(event.Data) > storage.MaxAgentEventBytes || !json.Valid(event.Data) {
			return false, fmt.Errorf("task event must contain valid JSON up to %d bytes", storage.MaxAgentEventBytes)
		}
		task.Step = event.Step
		return true, record(ctx, tx, task, event.Kind, event.Data)
	})
}
