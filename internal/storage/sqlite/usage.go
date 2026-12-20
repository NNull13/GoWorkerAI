package sqlite

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/NNull13/GoWorkerAI/internal/storage"
	"github.com/NNull13/GoWorkerAI/internal/tasks"
)

// RecordUsage stores what an attempt consumed, once per attempt.
func (s *Store) RecordUsage(ctx context.Context, id, attempt string, usage storage.AttemptUsage) error {
	return s.write(ctx, func(tx *sql.Tx) error {
		var ordinal int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM attempts
			WHERE task_id = ? AND rowid <= (SELECT rowid FROM attempts WHERE id = ? AND task_id = ?)`,
			id, attempt, id).Scan(&ordinal); err != nil {
			return err
		}
		if ordinal == 0 {
			return fmt.Errorf("%w: attempt does not belong to task %s", storage.ErrConflict, id)
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO usage
			(task_id, attempt, profile, provider, started_at, duration_ms,
			 tokens_in, tokens_out, cached, reasoning, cost_micro_usd)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			id, ordinal, usage.Profile, usage.Provider, usage.StartedAt.UnixNano(), usage.Duration.Milliseconds(),
			usage.TokensIn, usage.TokensOut, usage.Cached, usage.Reasoning, usage.CostMicroUSD)
		return err
	})
}

// UsageSince returns attempts that started at or after since, oldest first.
func (s *Store) UsageSince(ctx context.Context, since time.Time) ([]storage.AttemptUsage, error) {
	rows, err := s.readDB.QueryContext(ctx, `SELECT task_id, attempt, profile, provider, started_at, duration_ms,
		tokens_in, tokens_out, cached, reasoning, cost_micro_usd
		FROM usage WHERE started_at >= ? ORDER BY started_at, task_id, attempt`, since.UnixNano())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []storage.AttemptUsage{}
	for rows.Next() {
		var u storage.AttemptUsage
		var started, duration int64
		var in, outTokens, cached, reasoning, cost sql.NullInt64
		if err := rows.Scan(&u.TaskID, &u.Attempt, &u.Profile, &u.Provider, &started, &duration,
			&in, &outTokens, &cached, &reasoning, &cost); err != nil {
			return nil, err
		}
		u.StartedAt = time.Unix(0, started).UTC()
		u.Duration = time.Duration(duration) * time.Millisecond
		u.TokensIn, u.TokensOut, u.Cached = nullable(in), nullable(outTokens), nullable(cached)
		u.Reasoning, u.CostMicroUSD = nullable(reasoning), nullable(cost)
		out = append(out, u)
	}
	return out, rows.Err()
}

func nullable(v sql.NullInt64) *int64 {
	if !v.Valid {
		return nil
	}
	return &v.Int64
}

// PauseQuota closes the attempt and holds the task until resumeAt.
func (s *Store) PauseQuota(ctx context.Context, id, attempt string, resumeAt time.Time, session, reason string) error {
	return s.write(ctx, func(tx *sql.Tx) error {
		task, err := ownedTask(ctx, tx, id, attempt)
		if err != nil {
			return err
		}
		if task.Status == tasks.Cancelling {
			return finish(ctx, tx, task, tasks.Cancelled, "cancel_requested", tasks.Delivery{})
		}
		if err := closeAttempt(ctx, tx, task, tasks.PausedQuota); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE tasks
			SET status = 'paused_quota', attempt_id = NULL, reason = ?, resume_at = ?, session_id = NULLIF(?, '')
			WHERE id = ?`, reason, resumeAt.UnixNano(), session, id); err != nil {
			return err
		}
		return recordFields(ctx, tx, task, tasks.EventKind(tasks.PausedQuota), map[string]string{
			"attempt_id": attempt, "reason": reason, "resume_at": resumeAt.UTC().Format(time.RFC3339),
		})
	})
}

// DuePaused returns paused_quota tasks whose resume time has come, oldest first.
func (s *Store) DuePaused(ctx context.Context, now time.Time) ([]tasks.Task, error) {
	rows, err := s.readDB.QueryContext(ctx, "SELECT "+taskColumns+" FROM tasks INDEXED BY task_due_paused WHERE status = 'paused_quota' AND resume_at <= ? ORDER BY seq", now.UnixNano())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	due := []tasks.Task{}
	for rows.Next() {
		task, err := scanTask(rows)
		if err != nil {
			return nil, err
		}
		due = append(due, task)
	}
	return due, rows.Err()
}

// Requeue puts a paused_quota task back in the queue, keeping its session and step.
func (s *Store) Requeue(ctx context.Context, id string) error {
	return s.write(ctx, func(tx *sql.Tx) error {
		task, err := getTask(ctx, tx, id)
		if err != nil {
			return err
		}
		if task.Status != tasks.PausedQuota {
			return fmt.Errorf("%w: task %s is %s, not paused_quota", storage.ErrConflict, id, task.Status)
		}
		if _, err := tx.ExecContext(ctx, "UPDATE tasks SET status = 'queued', reason = '', resume_at = NULL WHERE id = ?", id); err != nil {
			return err
		}
		return record(ctx, tx, task, tasks.EventKind(tasks.Queued), nil)
	})
}

// FailPaused ends a paused_quota task as failed.
func (s *Store) FailPaused(ctx context.Context, id, reason string) error {
	return s.write(ctx, func(tx *sql.Tx) error {
		task, err := getTask(ctx, tx, id)
		if err != nil {
			return err
		}
		if task.Status != tasks.PausedQuota {
			return fmt.Errorf("%w: task %s is %s, not paused_quota", storage.ErrConflict, id, task.Status)
		}
		return finish(ctx, tx, task, tasks.Failed, reason, tasks.Delivery{})
	})
}
