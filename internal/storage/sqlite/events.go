package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
)

// record writes one audit event and names the actor of ctx in its data.
func record(ctx context.Context, tx *sql.Tx, taskNum, attemptNum int64, step int, kind tasks.EventKind, data json.RawMessage, createdAt int64) error {
	if len(data) == 0 {
		data = json.RawMessage("{}")
	}
	// A mailbox entry goes to a coordinator agent as it is.
	if actor := tasks.ActorFrom(ctx); actor.Kind != "" && kind != tasks.Mailbox {
		var err error
		if data, err = withActor(data, actor); err != nil {
			return err
		}
	}
	if len(data) > maxEventDataBytes {
		return fmt.Errorf("event data exceeds %d bytes", maxEventDataBytes)
	}
	var taskID, attemptID sql.NullInt64
	if taskNum > 0 {
		taskID = sql.NullInt64{Int64: taskNum, Valid: true}
	}
	if attemptNum > 0 {
		attemptID = sql.NullInt64{Int64: attemptNum, Valid: true}
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO events (task_id, attempt_id, step, kind, ephemeral, data, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?)`, taskID, attemptID, step, kind, isEphemeral(kind), string(data), createdAt)
	return err
}

// withActor adds actor to the JSON object data unless it names one already.
func withActor(data json.RawMessage, actor tasks.Actor) (json.RawMessage, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return nil, fmt.Errorf("event data: %w", err)
	}
	if _, ok := fields["actor"]; ok {
		return data, nil
	}
	value, err := json.Marshal(actor)
	if err != nil {
		return nil, err
	}
	if fields == nil {
		fields = map[string]json.RawMessage{}
	}
	fields["actor"] = value
	return json.Marshal(fields)
}

func recordFields(ctx context.Context, tx *sql.Tx, taskNum, attemptNum int64, step int, kind tasks.EventKind, fields map[string]string, createdAt int64) error {
	data, err := json.Marshal(fields)
	if err != nil {
		return err
	}
	return record(ctx, tx, taskNum, attemptNum, step, kind, data, createdAt)
}

func isEphemeral(kind tasks.EventKind) int {
	switch kind {
	case tasks.AgentMessage, tasks.AgentToolCall, tasks.AgentToolResult, tasks.AgentFileChange, tasks.AgentUsage:
		return 1
	default:
		return 0
	}
}

// Events returns committed audit events in sequence order, optionally filtered by kind.
func (s *Store) Events(ctx context.Context, id string, kinds ...tasks.EventKind) ([]tasks.Event, error) {
	taskNum, err := parseID(taskPrefix, id)
	if err != nil {
		return nil, err
	}
	if _, err := getTask(ctx, s.readDB, taskNum); err != nil {
		return nil, err
	}
	audit, err := queryEvents(ctx, s.readDB, taskNum, kinds)
	if err != nil {
		return nil, err
	}
	events := make([]tasks.Event, len(audit))
	for i, event := range audit {
		events[i] = event.Event
	}
	return events, nil
}

func queryEvents(ctx context.Context, q queryer, taskNum int64, kinds []tasks.EventKind) ([]storage.AuditEvent, error) {
	query := `SELECT e.seq, e.kind, e.step, e.data, e.created_at, COALESCE(a.attempt_no, 0)
		FROM events e LEFT JOIN attempts a ON a.id = e.attempt_id WHERE e.task_id = ?`
	args := []any{taskNum}
	if len(kinds) > 0 {
		allMilestones := true
		for _, kind := range kinds {
			if isEphemeral(kind) != 0 {
				allMilestones = false
				break
			}
		}
		if allMilestones {
			query += " AND e.ephemeral = 0"
		}
		query += " AND e.kind IN (?" + strings.Repeat(", ?", len(kinds)-1) + ")"
		for _, kind := range kinds {
			args = append(args, kind)
		}
	}
	rows, err := q.QueryContext(ctx, query+" ORDER BY e.seq", args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	events := []storage.AuditEvent{}
	for rows.Next() {
		var event storage.AuditEvent
		var data string
		var createdAt int64
		if err := rows.Scan(&event.Seq, &event.Kind, &event.Step, &data, &createdAt, &event.Attempt); err != nil {
			return nil, err
		}
		event.Data = json.RawMessage(data)
		event.At = time.UnixMilli(createdAt).UTC()
		events = append(events, event)
	}
	return events, rows.Err()
}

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
				tasks.MemberQueued, tasks.MemberAssigned, tasks.CheckQueued, tasks.CheckPassed, tasks.WorkspaceCreated, tasks.WorkspaceSetUp:
			case tasks.FixAttemptStarted, tasks.ToolStarted, tasks.BranchPushed, tasks.WorkflowSending, tasks.TasksSent, tasks.ModelSelected, tasks.ModelFallback:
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
			tasks.DeliveryStarted, tasks.Delivered, tasks.DeliveryFailed, tasks.TaskHandled, tasks.CancelRequested,
			tasks.ConflictReturned, tasks.AgentError:
		default:
			return false, fmt.Errorf("invalid task event kind %q", event.Kind)
		}
		if len(event.Data) > storage.MaxAgentEventBytes || !json.Valid(event.Data) {
			return false, fmt.Errorf("task event must contain valid JSON up to %d bytes", storage.MaxAgentEventBytes)
		}
		return true, record(ctx, tx, taskNum, 0, event.Step, event.Kind, event.Data, s.nowMillis())
	})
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
