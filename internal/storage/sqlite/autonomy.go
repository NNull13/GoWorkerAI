package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
)

// Queued returns the tasks that have not started yet, oldest first.
func (s *Store) Queued(ctx context.Context) ([]tasks.Task, error) {
	rows, err := s.readDB.QueryContext(ctx, "SELECT "+taskColumns+" "+taskFrom+" WHERE t.status = 'queued' ORDER BY t.id")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var queued []tasks.Task
	for rows.Next() {
		task, err := scanTask(rows)
		if err != nil {
			return nil, err
		}
		queued = append(queued, task)
	}
	return queued, rows.Err()
}

// QueuedRevisions returns the distinct revisions of the queued tasks.
func (s *Store) QueuedRevisions(ctx context.Context) ([]string, error) {
	rows, err := s.readDB.QueryContext(ctx, "SELECT DISTINCT revision_id FROM tasks WHERE status = 'queued' ORDER BY revision_id")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var revisions []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		revisions = append(revisions, id)
	}
	return revisions, rows.Err()
}

// DayUsage counts the recorded tokens and the started tasks since a time. A
// parallel branch spends the tokens of its workflow and is not one more task.
func (s *Store) DayUsage(ctx context.Context, since time.Time, project, workflow string) (storage.DayUsage, error) {
	from := since.UTC().UnixMilli()
	var usage storage.DayUsage
	err := s.readDB.QueryRowContext(ctx, `SELECT
		(SELECT COALESCE(SUM(COALESCE(u.tokens_in, 0) + COALESCE(u.tokens_out, 0)), 0)
			FROM step_usage u JOIN tasks t ON t.id = u.task_id
			WHERE u.started_at >= ?1 AND ?2 IN ('', t.project) AND (?3 IN ('', t.workflow) OR t.workflow GLOB 'parallel/' || ?3 || '/*')),
		(SELECT COUNT(*) FROM attempts a JOIN tasks t ON t.id = a.task_id
			WHERE a.attempt_no = 1 AND a.opened_at >= ?1 AND ?2 IN ('', t.project) AND ?3 IN ('', t.workflow) AND t.workflow NOT GLOB 'parallel/*')`,
		from, project, workflow).Scan(&usage.Tokens, &usage.Started)
	return usage, err
}

// SetAutonomy stores the autonomy kill switch with its audit event.
func (s *Store) SetAutonomy(ctx context.Context, paused bool, who storage.Autonomy) error {
	kind, fields, stored := tasks.AutonomyResumed, map[string]string{"by": who.By}, storage.Autonomy{}
	if paused {
		kind, fields, stored = tasks.AutonomyPaused, map[string]string{"by": who.By, "why": who.Why}, who
	}
	return s.writeIf(ctx, func(tx *sql.Tx) (bool, error) {
		now := s.nowMillis()
		result, err := tx.ExecContext(ctx, `UPDATE hub_state SET autonomy_paused = ?1, autonomy_by = ?2, autonomy_why = ?3, updated_at = ?4
			WHERE autonomy_paused <> ?1`, paused, stored.By, stored.Why, now)
		if err != nil {
			return false, err
		}
		changed, err := result.RowsAffected()
		if err != nil || changed == 0 {
			return false, err
		}
		return true, recordFields(ctx, tx, 0, 0, 0, kind, fields, now)
	})
}

// checkAutonomy refuses, inside a transaction, what the kill switch holds.
func checkAutonomy(ctx context.Context, tx *sql.Tx) error {
	var paused bool
	if err := tx.QueryRowContext(ctx, "SELECT autonomy_paused FROM hub_state").Scan(&paused); err != nil {
		return err
	}
	if paused {
		return storage.ErrAutonomyPaused
	}
	return nil
}

// RecordHubEvent appends an audit event that belongs to no task.
func (s *Store) RecordHubEvent(ctx context.Context, kind tasks.EventKind, data json.RawMessage) error {
	return s.write(ctx, func(tx *sql.Tx) error {
		return record(ctx, tx, 0, 0, 0, kind, data, s.nowMillis())
	})
}
