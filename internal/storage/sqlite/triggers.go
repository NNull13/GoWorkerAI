package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	"github.com/NNull13/GoWorkerAI/v2/internal/triggers"
)

// syncTriggers reconciles runtime state with the published trigger
// definitions, which map each active trigger ID to its source identity. A nil
// map means no trigger is active. State of a trigger whose identity is
// unchanged, including its pause and cursor, is kept. A changed identity
// resets the schedule and records a skip for any pending slot it drops.
func syncTriggers(ctx context.Context, tx *sql.Tx, definitions map[string]string, now int64) error {
	type prior struct{ sourceKey, pending string }
	existing := make(map[string]prior)
	rows, err := tx.QueryContext(ctx, "SELECT id, source_key, pending FROM trigger_state")
	if err != nil {
		return err
	}
	for rows.Next() {
		var id string
		var p prior
		if err := rows.Scan(&id, &p.sourceKey, &p.pending); err != nil {
			rows.Close()
			return err
		}
		existing[id] = p
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return err
	}
	for _, id := range slices.Sorted(maps.Keys(existing)) {
		if _, active := definitions[id]; active {
			continue
		}
		if _, err := tx.ExecContext(ctx, "DELETE FROM trigger_state WHERE id = ?", id); err != nil {
			return err
		}
	}
	publishedAt := time.UnixMilli(now).UTC()
	cursor := publishedAt.Truncate(time.Minute).Format(time.RFC3339)
	// Fixed milliseconds distinguish an exact minute from a legacy rounded cursor.
	exactCursor := publishedAt.Format("2006-01-02T15:04:05.000Z07:00")
	for _, id := range slices.Sorted(maps.Keys(definitions)) {
		sourceKey := definitions[id]
		start := cursor
		source, _, _ := strings.Cut(sourceKey, "/")
		switch source {
		case triggers.FireSource:
			start = ""
		case triggers.GitHubSource, triggers.PullRequestSource:
			start = exactCursor
		}
		if seq, waits, err := finishedStart(ctx, tx, sourceKey); err != nil {
			return err
		} else if waits {
			start = seq
		}
		old, found := existing[id]
		switch {
		case !found:
			if _, err := tx.ExecContext(ctx, "INSERT INTO trigger_state (id, source_key, cursor) VALUES (?, ?, ?)",
				id, sourceKey, start); err != nil {
				return err
			}
		case old.sourceKey != sourceKey:
			if _, err := tx.ExecContext(ctx, `UPDATE trigger_state SET source_key = ?, cursor = ?, pending = '',
				deferred = '', next_poll_at = NULL, last_polled_at = NULL, last_error = '', failures = 0
				WHERE id = ?`, sourceKey, start, id); err != nil {
				return err
			}
			if old.pending != "" {
				event := storage.TriggerEvent{Kind: tasks.TriggerSkipped, ID: id, Item: old.pending, Reason: "schedule changed"}
				if err := recordTrigger(ctx, tx, event, "", now); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

const triggerColumns = "id, cursor, pending, deferred, next_poll_at, last_polled_at, last_error, paused, failures"

// TriggerState returns the runtime state of an active trigger.
func (s *Store) TriggerState(ctx context.Context, id string) (storage.TriggerState, error) {
	state, err := scanTrigger(s.readDB.QueryRowContext(ctx, "SELECT "+triggerColumns+" FROM trigger_state WHERE id = ?", id))
	if err != nil {
		return storage.TriggerState{}, findError(err)
	}
	return state, nil
}

// TriggerStates returns the state of every active trigger, in ID order.
func (s *Store) TriggerStates(ctx context.Context) ([]storage.TriggerState, error) {
	rows, err := s.readDB.QueryContext(ctx, "SELECT "+triggerColumns+" FROM trigger_state ORDER BY id")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var states []storage.TriggerState
	for rows.Next() {
		state, err := scanTrigger(rows)
		if err != nil {
			return nil, err
		}
		states = append(states, state)
	}
	return states, rows.Err()
}

func scanTrigger(row interface{ Scan(dest ...any) error }) (state storage.TriggerState, err error) {
	var lastPolled, nextPoll sql.NullInt64
	err = row.Scan(&state.ID, &state.Cursor, &state.Pending, &state.Deferred, &nextPoll, &lastPolled, &state.LastError,
		&state.Paused, &state.Failures)
	if nextPoll.Valid {
		state.NextPollAt = new(time.UnixMilli(nextPoll.Int64).UTC())
	}
	if lastPolled.Valid {
		state.LastPolledAt = new(time.UnixMilli(lastPolled.Int64).UTC())
	}
	return state, err
}

// SetTriggerPaused toggles a trigger without changing its cursor. A change
// records trigger_paused or trigger_resumed; setting the current value again
// records nothing.
func (s *Store) SetTriggerPaused(ctx context.Context, id string, paused bool) error {
	return s.write(ctx, func(tx *sql.Tx) error {
		var current bool
		if err := tx.QueryRowContext(ctx, "SELECT paused FROM trigger_state WHERE id = ?", id).Scan(&current); err != nil {
			return findError(err)
		}
		if current == paused {
			return nil
		}
		if _, err := tx.ExecContext(ctx, `UPDATE trigger_state SET paused = ?, next_poll_at = NULL WHERE id = ?`, paused, id); err != nil {
			return err
		}
		kind := tasks.TriggerResumed
		if paused {
			kind = tasks.TriggerPaused
		}
		return recordTrigger(ctx, tx, storage.TriggerEvent{Kind: kind, ID: id}, "", s.nowMillis())
	})
}

// SaveTrigger commits a schedule checkpoint and any associated audit events.
func (s *Store) SaveTrigger(ctx context.Context, state *storage.TriggerState, events ...storage.TriggerEvent) error {
	return s.write(ctx, func(tx *sql.Tx) error {
		if state != nil {
			result, err := tx.ExecContext(ctx, `UPDATE trigger_state SET cursor = ?, pending = ?, deferred = ?,
				next_poll_at = ?, last_polled_at = ?, last_error = ?, failures = ? WHERE id = ?`, state.Cursor,
				state.Pending, state.Deferred, triggerTime(state.NextPollAt), triggerTime(state.LastPolledAt),
				state.LastError, state.Failures, state.ID)
			if err := triggerUpdated(result, err); err != nil {
				return err
			}
		}
		now := s.nowMillis()
		for _, event := range events {
			if err := recordTrigger(ctx, tx, event, "", now); err != nil {
				return err
			}
		}
		return nil
	})
}

func triggerUpdated(result sql.Result, err error) error {
	if err != nil {
		return err
	}
	count, err := result.RowsAffected()
	if err == nil && count == 0 {
		return storage.ErrNotFound
	}
	return err
}

func triggerTime(t *time.Time) any {
	if t == nil {
		return nil
	}
	return t.UnixMilli()
}

func recordTrigger(ctx context.Context, tx *sql.Tx, event storage.TriggerEvent, admittedID string, now int64) error {
	fields := map[string]any{"trigger_id": event.ID}
	for name, value := range map[string]string{"item": event.Item, "title": event.Title, "reason": event.Reason, "detail": event.Detail, "task_id": admittedID} {
		if value != "" {
			fields[name] = value
		}
	}
	if len(event.Facts) > 0 {
		fields["facts"] = event.Facts
	}
	data, err := json.Marshal(fields)
	if err != nil {
		return err
	}
	return record(ctx, tx, 0, 0, 0, event.Kind, data, now)
}

// TriggerEvents returns the newest audit events for an active trigger, newest first.
func (s *Store) TriggerEvents(ctx context.Context, id string, limit int) ([]tasks.Event, error) {
	rows, err := s.readDB.QueryContext(ctx, `SELECT seq, kind, data, created_at FROM events
		WHERE task_id IS NULL AND kind IN ('trigger_fired', 'trigger_skipped', 'trigger_admitted', 'trigger_error',
			'trigger_paused', 'trigger_resumed', 'rail_blocked_admission') AND json_extract(data, '$.trigger_id') = ? ORDER BY seq DESC LIMIT ?`, id, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	events := make([]tasks.Event, 0, limit)
	for rows.Next() {
		var event tasks.Event
		var data string
		var at int64
		if err := rows.Scan(&event.Seq, &event.Kind, &data, &at); err != nil {
			return nil, err
		}
		event.Data = json.RawMessage(data)
		event.At = time.UnixMilli(at).UTC()
		events = append(events, event)
	}
	return events, rows.Err()
}

func checkTriggerAdmission(ctx context.Context, tx *sql.Tx, source string, rule *storage.TriggerAdmission, now int64) error {
	var paused bool
	if err := tx.QueryRowContext(ctx, "SELECT paused FROM trigger_state WHERE id = ?", rule.ID).Scan(&paused); err != nil {
		return findError(err)
	}
	if paused {
		return storage.ErrTriggerPaused
	}
	if err := checkAutonomy(ctx, tx); err != nil {
		return err
	}
	if rule.MaxPerDay == 0 && rule.MaxPerHour == 0 && rule.MaxOpen == 0 {
		return nil
	}
	var hourly, daily, open int
	hourAgo := now - time.Hour.Milliseconds()
	dayAgo := now - (24 * time.Hour).Milliseconds()
	if err := tx.QueryRowContext(ctx, `SELECT
		COUNT(*) FILTER (WHERE created_at > ?),
		COUNT(*) FILTER (WHERE created_at > ?),
		COUNT(*) FILTER (WHERE finished_at IS NULL)
		FROM tasks WHERE source = ? AND (created_at > ? OR finished_at IS NULL)`,
		hourAgo, dayAgo, source, dayAgo).Scan(&hourly, &daily, &open); err != nil {
		return err
	}
	switch {
	case rule.MaxPerHour > 0 && hourly >= rule.MaxPerHour:
		return &storage.TriggerLimitError{Limit: "max_per_hour"}
	case rule.MaxPerDay > 0 && daily >= rule.MaxPerDay:
		return &storage.TriggerLimitError{Limit: "max_per_day"}
	case rule.MaxOpen > 0 && open >= rule.MaxOpen:
		return &storage.TriggerLimitError{Limit: "max_open"}
	default:
		return nil
	}
}

// TriggeredDeliveries returns which of commits are deliveries of tasks that a
// trigger started, directly or through their parents.
func (s *Store) TriggeredDeliveries(ctx context.Context, commits []string) ([]string, error) {
	wanted, err := json.Marshal(commits)
	if err != nil {
		return nil, err
	}
	rows, err := s.readDB.QueryContext(ctx, `WITH RECURSIVE line(hash, source, parent) AS (
			SELECT json_extract(e.data, '$.commit'), t.source, t.parent_task_id
			FROM events e JOIN tasks t ON t.id = e.task_id
			WHERE e.kind = 'delivery_started' AND json_extract(e.data, '$.commit') IN (SELECT value FROM json_each(?))
			UNION
			SELECT line.hash, t.source, t.parent_task_id FROM line JOIN tasks t ON t.id = line.parent
		)
		SELECT DISTINCT hash FROM line WHERE source LIKE 'trigger/%'`, string(wanted))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var own []string
	for rows.Next() {
		var hash string
		if err := rows.Scan(&hash); err != nil {
			return nil, err
		}
		own = append(own, hash)
	}
	return own, rows.Err()
}
