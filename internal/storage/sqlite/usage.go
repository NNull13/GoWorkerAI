package sqlite

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/NNull13/GoWorkerAI/internal/storage"
	"github.com/NNull13/GoWorkerAI/internal/tasks"
)

// RecordStepUsage appends one step_usage row for an attempt. Rows without profile or
// provider are skipped so callers that never ran an agent step finish cleanly.
func (s *Store) RecordStepUsage(ctx context.Context, id, attempt string, usage storage.StepUsage) error {
	if usage.Profile == "" || usage.Provider == "" {
		return nil
	}
	taskNum, err := parseID(taskPrefix, id)
	if err != nil {
		return err
	}
	attemptNum, err := parseID(attemptPrefix, attempt)
	if err != nil {
		return fmt.Errorf("%w: attempt does not belong to task %s", storage.ErrConflict, id)
	}
	return s.write(ctx, func(tx *sql.Tx) error {
		var exists int
		if err := tx.QueryRowContext(ctx, `SELECT 1 FROM attempts WHERE id = ? AND task_id = ?`, attemptNum, taskNum).Scan(&exists); err != nil {
			if err == sql.ErrNoRows {
				return fmt.Errorf("%w: attempt does not belong to task %s", storage.ErrConflict, id)
			}
			return err
		}
		return insertStepUsage(ctx, tx, taskNum, attemptNum, usage)
	})
}

func insertStepUsage(ctx context.Context, tx *sql.Tx, taskNum, attemptNum int64, usage storage.StepUsage) error {
	if usage.Profile == "" || usage.Provider == "" {
		return nil
	}
	stepID := usage.StepID
	if stepID == "" {
		stepID = fmt.Sprintf("step_%d", usage.Step)
	}
	var seq int
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(seq), 0) + 1 FROM step_usage WHERE attempt_id = ?`, attemptNum).Scan(&seq); err != nil {
		return err
	}
	durationMS := max(int64(0), usage.Duration.Milliseconds())
	_, err := tx.ExecContext(ctx, `INSERT INTO step_usage
		(attempt_id, seq, task_id, step, step_id, member, profile, provider,
		 started_at, duration_ms, tokens_in, tokens_out, cached, reasoning, cost_micro_usd)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		attemptNum, seq, taskNum, usage.Step, stepID, usage.Member, usage.Profile, usage.Provider,
		usage.StartedAt.UTC().UnixMilli(), durationMS,
		usage.TokensIn, usage.TokensOut, usage.Cached, usage.Reasoning, usage.CostMicroUSD)
	return err
}

// UsageSince returns usage aggregated per (task, attempt_no, profile, provider)
// for rows that started at or after since, oldest first. Unknown counts stay nil.
func (s *Store) UsageSince(ctx context.Context, since time.Time) ([]storage.AttemptUsage, error) {
	rows, err := s.readDB.QueryContext(ctx, `SELECT u.task_id, a.attempt_no, u.profile, u.provider,
		MIN(u.started_at) AS started_at,
		SUM(u.duration_ms) AS duration_ms,
		CASE WHEN COUNT(u.tokens_in) > 0 THEN SUM(u.tokens_in) ELSE NULL END,
		CASE WHEN COUNT(u.tokens_out) > 0 THEN SUM(u.tokens_out) ELSE NULL END,
		CASE WHEN COUNT(u.cached) > 0 THEN SUM(u.cached) ELSE NULL END,
		CASE WHEN COUNT(u.reasoning) > 0 THEN SUM(u.reasoning) ELSE NULL END,
		CASE WHEN COUNT(u.cost_micro_usd) > 0 THEN SUM(u.cost_micro_usd) ELSE NULL END
		FROM step_usage u
		JOIN attempts a ON a.id = u.attempt_id
		WHERE u.started_at >= ?
		GROUP BY u.task_id, a.attempt_no, u.profile, u.provider
		ORDER BY started_at, u.task_id, a.attempt_no, u.profile, u.provider`, since.UTC().UnixMilli())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []storage.AttemptUsage{}
	for rows.Next() {
		var u storage.AttemptUsage
		var taskNum int64
		var started, duration int64
		var in, outTokens, cached, reasoning, cost sql.NullInt64
		if err := rows.Scan(&taskNum, &u.Attempt, &u.Profile, &u.Provider, &started, &duration,
			&in, &outTokens, &cached, &reasoning, &cost); err != nil {
			return nil, err
		}
		u.TaskID = formatID(taskPrefix, taskNum)
		u.StartedAt = time.UnixMilli(started).UTC()
		u.Duration = time.Duration(duration) * time.Millisecond
		u.TokensIn, u.TokensOut, u.Cached = nullable(in), nullable(outTokens), nullable(cached)
		u.Reasoning, u.CostMicroUSD = nullable(reasoning), nullable(cost)
		out = append(out, u)
	}
	return out, rows.Err()
}

// TaskSteps returns per-step usage rows for one task in execution order.
// Unknown counts and costs stay nil.
func (s *Store) TaskSteps(ctx context.Context, id string) ([]storage.StepUsage, error) {
	taskNum, err := parseID(taskPrefix, id)
	if err != nil {
		return nil, err
	}
	rows, err := s.readDB.QueryContext(ctx, `SELECT u.step, u.step_id, u.member, u.profile, u.provider,
		u.started_at, u.duration_ms, u.tokens_in, u.tokens_out, u.cached, u.reasoning, u.cost_micro_usd
		FROM step_usage u
		JOIN attempts a ON a.id = u.attempt_id
		WHERE u.task_id = ?
		ORDER BY a.attempt_no, u.seq`, taskNum)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []storage.StepUsage{}
	for rows.Next() {
		var u storage.StepUsage
		var started, duration int64
		var in, outTokens, cached, reasoning, cost sql.NullInt64
		if err := rows.Scan(&u.Step, &u.StepID, &u.Member, &u.Profile, &u.Provider,
			&started, &duration, &in, &outTokens, &cached, &reasoning, &cost); err != nil {
			return nil, err
		}
		u.StartedAt = time.UnixMilli(started).UTC()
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
			return s.finish(ctx, tx, task, attemptNum, tasks.Cancelled, "cancel_requested", tasks.Delivery{})
		}
		now := s.nowMillis()
		if _, err := tx.ExecContext(ctx, "DELETE FROM slots WHERE task_id = ?", taskNum); err != nil {
			return err
		}
		if err := closeAttempt(ctx, tx, attemptNum, tasks.PausedQuota, now); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE tasks
			SET status = 'paused_quota', reason = ?, resume_at = ?, provider_session = NULLIF(?, '')
			WHERE id = ?`, reason, resumeAt.UTC().UnixMilli(), session, taskNum); err != nil {
			return err
		}
		return recordFields(ctx, tx, taskNum, attemptNum, task.Step, tasks.EventKind(tasks.PausedQuota), map[string]string{
			"attempt_id": attempt, "reason": reason, "resume_at": resumeAt.UTC().Format(time.RFC3339),
		}, now)
	})
}

// DuePaused returns paused_quota tasks whose resume time has come, oldest first.
func (s *Store) DuePaused(ctx context.Context, now time.Time) ([]tasks.Task, error) {
	rows, err := s.readDB.QueryContext(ctx, "SELECT "+taskColumns+" FROM tasks t INDEXED BY tasks_due_paused LEFT JOIN slots sl ON sl.task_id = t.id WHERE t.status = 'paused_quota' AND t.resume_at <= ? ORDER BY t.resume_at, t.id", now.UTC().UnixMilli())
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
	taskNum, err := parseID(taskPrefix, id)
	if err != nil {
		return err
	}
	return s.write(ctx, func(tx *sql.Tx) error {
		task, err := getTask(ctx, tx, taskNum)
		if err != nil {
			return err
		}
		if task.Status != tasks.PausedQuota {
			return fmt.Errorf("%w: task %s is %s, not paused_quota", storage.ErrConflict, id, task.Status)
		}
		if _, err := tx.ExecContext(ctx, "UPDATE tasks SET status = 'queued', reason = '', resume_at = NULL WHERE id = ?", taskNum); err != nil {
			return err
		}
		return record(ctx, tx, taskNum, 0, task.Step, tasks.EventKind(tasks.Queued), nil, s.nowMillis())
	})
}

// FailPaused ends a paused_quota task as failed.
func (s *Store) FailPaused(ctx context.Context, id, reason string) error {
	taskNum, err := parseID(taskPrefix, id)
	if err != nil {
		return err
	}
	return s.write(ctx, func(tx *sql.Tx) error {
		task, err := getTask(ctx, tx, taskNum)
		if err != nil {
			return err
		}
		if task.Status != tasks.PausedQuota {
			return fmt.Errorf("%w: task %s is %s, not paused_quota", storage.ErrConflict, id, task.Status)
		}
		return s.finish(ctx, tx, task, 0, tasks.Failed, reason, tasks.Delivery{})
	})
}
