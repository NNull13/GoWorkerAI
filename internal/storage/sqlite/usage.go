package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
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
			if errors.Is(err, sql.ErrNoRows) {
				return fmt.Errorf("%w: attempt does not belong to task %s", storage.ErrConflict, id)
			}
			return err
		}
		return insertStepUsage(ctx, tx, taskNum, attemptNum, usage)
	})
}

// RecordTimeoutContinuation records a timeout retry and its usage atomically.
func (s *Store) RecordTimeoutContinuation(ctx context.Context, id, attempt string, event tasks.Event, usage ...storage.StepUsage) error {
	taskNum, err := parseID(taskPrefix, id)
	if err != nil {
		return err
	}
	attemptNum, err := parseID(attemptPrefix, attempt)
	if err != nil {
		return fmt.Errorf("%w: attempt does not own task %s", storage.ErrConflict, id)
	}
	if event.Kind != tasks.AgentError || len(event.Data) > storage.MaxAgentEventBytes || !json.Valid(event.Data) {
		return errors.New("invalid timeout continuation event")
	}
	return s.write(ctx, func(tx *sql.Tx) error {
		task, err := ownedTask(ctx, tx, taskNum, attemptNum)
		if err != nil {
			return err
		}
		switch task.Status {
		case tasks.Cancelling:
			return storage.ErrCancelRequested
		case tasks.Running:
		default:
			return fmt.Errorf("%w: task %s is %s", storage.ErrConflict, id, task.Status)
		}
		for _, row := range usage {
			if err := insertStepUsage(ctx, tx, taskNum, attemptNum, row); err != nil {
				return err
			}
		}
		return record(ctx, tx, taskNum, attemptNum, event.Step, event.Kind, event.Data, s.nowMillis())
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
		(attempt_id, seq, task_id, step, step_id, member, profile, provider, model,
		 effort, started_at, duration_ms, tokens_in, tokens_out, cached, reasoning, cost_micro_usd)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		attemptNum, seq, taskNum, usage.Step, stepID, usage.Member, usage.Profile, usage.Provider, usage.Model, usage.Effort,
		usage.StartedAt.UTC().UnixMilli(), durationMS,
		usage.TokensIn, usage.TokensOut, usage.Cached, usage.Reasoning, usage.CostMicroUSD)
	return err
}

// UsageSince returns usage aggregated per (task, attempt_no, member, profile, provider)
// for rows that started at or after since, oldest first. Unknown counts stay nil.
func (s *Store) UsageSince(ctx context.Context, since time.Time) ([]storage.AttemptUsage, error) {
	rows, err := s.readDB.QueryContext(ctx, `SELECT u.task_id, a.attempt_no, u.member, u.profile, u.provider,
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
		GROUP BY u.task_id, a.attempt_no, u.member, u.profile, u.provider
		ORDER BY started_at, u.task_id, a.attempt_no, u.member, u.profile, u.provider`, since.UTC().UnixMilli())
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
		if err := rows.Scan(&taskNum, &u.Attempt, &u.Member, &u.Profile, &u.Provider, &started, &duration,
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

// ModelUsageSince reports usage by UTC step start day, provider and model.
func (s *Store) ModelUsageSince(ctx context.Context, since time.Time) ([]storage.ModelUsage, error) {
	rows, err := s.readDB.QueryContext(ctx, `SELECT date(started_at / 1000.0, 'unixepoch') AS day, provider, model,
		json_group_array(DISTINCT member) FILTER (WHERE member <> ''),
		COUNT(*), COUNT(*) - COUNT(tokens_in), COUNT(*) - COUNT(tokens_out),
		COUNT(*) - COUNT(cached), COUNT(*) - COUNT(cost_micro_usd),
		COALESCE(SUM(tokens_in), 0), COALESCE(SUM(tokens_out), 0), COALESCE(SUM(cached), 0),
		COALESCE(SUM(reasoning), 0), COALESCE(SUM(cost_micro_usd), 0), SUM(duration_ms)
		FROM step_usage INDEXED BY step_usage_started WHERE started_at >= ?
		GROUP BY day, provider, model ORDER BY day, provider, model`, since.UnixMilli())
	if err != nil {
		return nil, fmt.Errorf("query model usage: %w", err)
	}
	defer rows.Close()
	out := []storage.ModelUsage{}
	for rows.Next() {
		var usage storage.ModelUsage
		var members []byte
		if err := rows.Scan(&usage.Day, &usage.Provider, &usage.Model, &members,
			&usage.Attempts, &usage.UnknownAttempts, &usage.UnknownOutputAttempts, &usage.UnknownCacheAttempts, &usage.UnknownCostAttempts,
			&usage.TokensIn, &usage.TokensOut, &usage.Cached, &usage.Reasoning, &usage.CostMicroUSD, &usage.DurationMS); err != nil {
			return nil, fmt.Errorf("scan model usage: %w", err)
		}
		if err := json.Unmarshal(members, &usage.Members); err != nil {
			return nil, fmt.Errorf("decode model usage members: %w", err)
		}
		slices.Sort(usage.Members)
		out = append(out, usage)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read model usage: %w", err)
	}
	return out, nil
}

// ModelTokensSince totals input and output counts for models on one adapter.
// Cached and reasoning counts are already included in the corresponding totals.
func (s *Store) ModelTokensSince(ctx context.Context, provider string, since time.Time) (map[string]int64, error) {
	rows, err := s.readDB.QueryContext(ctx, `SELECT model, SUM(COALESCE(tokens_in, 0) + COALESCE(tokens_out, 0))
		FROM step_usage WHERE provider = ? AND started_at >= ? AND model <> '' GROUP BY model`,
		provider, since.UTC().UnixMilli())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	totals := make(map[string]int64)
	for rows.Next() {
		var model string
		var tokens int64
		if err := rows.Scan(&model, &tokens); err != nil {
			return nil, err
		}
		totals[model] = tokens
	}
	return totals, rows.Err()
}

// ProfileTurns lists the adapters and models that ran a profile since a time,
// the one that was used longest ago first.
func (s *Store) ProfileTurns(ctx context.Context, profile string, since time.Time) ([]storage.ProviderModel, error) {
	rows, err := s.readDB.QueryContext(ctx, `SELECT provider, model FROM step_usage
		WHERE profile = ? AND started_at >= ? GROUP BY provider, model ORDER BY MAX(started_at)`,
		profile, since.UTC().UnixMilli())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var turns []storage.ProviderModel
	for rows.Next() {
		var turn storage.ProviderModel
		if err := rows.Scan(&turn.Provider, &turn.Model); err != nil {
			return nil, err
		}
		turns = append(turns, turn)
	}
	return turns, rows.Err()
}

// TaskSteps returns per-step usage rows for one task in execution order.
// Unknown counts and costs stay nil.
func (s *Store) TaskSteps(ctx context.Context, id string) ([]storage.StepUsage, error) {
	taskNum, err := parseID(taskPrefix, id)
	if err != nil {
		return nil, err
	}
	return queryTaskSteps(ctx, s.readDB, taskNum)
}

const stepUsageRows = `SELECT u.task_id, a.attempt_no, u.step, u.step_id, u.member, u.profile, u.provider, u.model, u.effort,
	u.started_at, u.duration_ms, u.tokens_in, u.tokens_out, u.cached, u.reasoning, u.cost_micro_usd
	FROM step_usage u
	JOIN attempts a ON a.id = u.attempt_id `

func queryTaskSteps(ctx context.Context, q queryer, taskNum int64) ([]storage.StepUsage, error) {
	out := []storage.StepUsage{}
	err := eachStepUsage(ctx, q, func(_ int64, u storage.StepUsage) { out = append(out, u) },
		"WHERE u.task_id = ? ORDER BY a.attempt_no, u.seq", taskNum)
	if err != nil {
		return nil, err
	}
	return out, nil
}

func eachStepUsage(ctx context.Context, q queryer, add func(int64, storage.StepUsage), where string, args ...any) error {
	rows, err := q.QueryContext(ctx, stepUsageRows+where, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var u storage.StepUsage
		var taskNum, started, duration int64
		var in, outTokens, cached, reasoning, cost sql.NullInt64
		if err := rows.Scan(&taskNum, &u.Attempt, &u.Step, &u.StepID, &u.Member, &u.Profile, &u.Provider, &u.Model, &u.Effort,
			&started, &duration, &in, &outTokens, &cached, &reasoning, &cost); err != nil {
			return err
		}
		u.StartedAt = time.UnixMilli(started).UTC()
		u.Duration = time.Duration(duration) * time.Millisecond
		u.TokensIn, u.TokensOut, u.Cached = nullable(in), nullable(outTokens), nullable(cached)
		u.Reasoning, u.CostMicroUSD = nullable(reasoning), nullable(cost)
		add(taskNum, u)
	}
	return rows.Err()
}

func nullable(v sql.NullInt64) *int64 {
	if !v.Valid {
		return nil
	}
	return &v.Int64
}

// PauseTask closes the attempt and holds the task until resumeAt.
func (s *Store) PauseTask(ctx context.Context, id, attempt string, resumeAt time.Time, session, reason string, notice ...storage.QuotaNotice) error {
	fields := map[string]any{}
	if len(notice) > 0 && notice[0].Provider != "" {
		fields["provider"] = notice[0].Provider
		fields["quota_reason"] = notice[0].Reason
		if notice[0].Model != "" {
			fields["model"] = notice[0].Model
		}
		if len(notice[0].Exhausted) > 0 {
			fields["exhausted"] = notice[0].Exhausted
			fields["limits"] = notice[0].Limits
		}
	}
	var moved storage.QuotaNotice
	if len(notice) > 0 {
		moved = notice[0]
	}
	return s.pause(ctx, id, attempt, resumeAt, session, reason, moved, fields)
}

// PauseDecision closes the attempt and holds the task until a person chooses
// the path of its current step.
func (s *Store) PauseDecision(ctx context.Context, id, attempt, session string, question json.RawMessage) error {
	return s.pause(ctx, id, attempt, time.Time{}, session, tasks.PauseDecisionNeeded, storage.QuotaNotice{}, map[string]any{"decision": question})
}

// PauseQuestion closes the attempt and holds the task until its question has an
// answer.
func (s *Store) PauseQuestion(ctx context.Context, id, attempt, session string, question json.RawMessage) error {
	return s.pause(ctx, id, attempt, time.Time{}, session, tasks.PauseAnswerNeeded, storage.QuotaNotice{}, map[string]any{"question": question})
}

// pause closes the attempt and records why its task is held. fields are the
// rest of the data of the paused event.
func (s *Store) pause(ctx context.Context, id, attempt string, resumeAt time.Time, session, reason string, moved storage.QuotaNotice, fields map[string]any) error {
	taskNum, err := parseID(taskPrefix, id)
	if err != nil {
		return err
	}
	attemptNum, err := parseID(attemptPrefix, attempt)
	if err != nil {
		return fmt.Errorf("%w: attempt does not own task %s", storage.ErrConflict, id)
	}
	fields["attempt_id"], fields["reason"] = attempt, reason
	var resumeMillis sql.NullInt64
	if !resumeAt.IsZero() {
		resumeMillis = sql.NullInt64{Int64: resumeAt.UTC().UnixMilli(), Valid: true}
		fields["resume_at"] = resumeAt.UTC().Format(time.RFC3339Nano)
	}
	data, err := json.Marshal(fields)
	if err != nil {
		return err
	}
	return s.write(ctx, func(tx *sql.Tx) error {
		task, err := ownedTask(ctx, tx, taskNum, attemptNum)
		if err != nil {
			return err
		}
		if task.Status == tasks.Cancelling {
			return s.finish(ctx, tx, task, attemptNum, tasks.Cancelled, "cancel_requested", tasks.Delivery{}, storage.HoldAll)
		}
		if moved.Revision != "" && moved.Revision != task.Revision {
			return storage.ErrRepinStale
		}
		now := s.nowMillis()
		if _, err := tx.ExecContext(ctx, "DELETE FROM slots WHERE task_id = ?", taskNum); err != nil {
			return err
		}
		if err := closeAttempt(ctx, tx, attemptNum, tasks.Paused, now); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE tasks
			SET status = 'paused', reason = ?, resume_at = ?, provider_session = NULLIF(?, '')
			WHERE id = ?`, reason, resumeMillis, session, taskNum); err != nil {
			return err
		}
		ready := ""
		switch {
		case reason == tasks.PauseConfigChanged:
			// Publication moved the pin while this attempt was using its old catalog.
			if moved.AttemptRevision != "" && task.Revision != moved.AttemptRevision {
				ready = "repinned"
			}
		case len(moved.Skip) > 0:
			ready = tasks.ReadyLimitSkipped
		}
		if ready != "" {
			if len(moved.Skip) > 0 {
				// Saved like the limits of a publication, so no restart forgets them.
				skip, err := json.Marshal(map[string]any{"from": task.Revision, "to": task.Revision, "quotas": moved.Skip})
				if err != nil {
					return err
				}
				if err := record(ctx, tx, taskNum, attemptNum, task.Step, tasks.TaskRepinned, skip, now); err != nil {
					return err
				}
			}
			return readyPaused(ctx, tx, task, map[string]string{"reason": ready}, now)
		}
		return record(ctx, tx, taskNum, attemptNum, task.Step, tasks.EventKind(tasks.Paused), data, now)
	})
}

// ChoosePath records the path that a person chose for a decision and readies
// the task after it.
func (s *Store) ChoosePath(ctx context.Context, id string, event tasks.Event) error {
	taskNum, err := parseID(taskPrefix, id)
	if err != nil {
		return err
	}
	return s.write(ctx, func(tx *sql.Tx) error {
		task, err := getTask(ctx, tx, taskNum)
		if err != nil {
			return err
		}
		if task.Status != tasks.Paused || task.Reason != tasks.PauseDecisionNeeded {
			return storage.Describe(storage.ErrConflict, "task %s is %s and does not wait for a path", id, task.Status)
		}
		if err := s.passSteps(ctx, tx, task, 0, []tasks.Event{event}); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "UPDATE tasks SET status = 'ready', reason = ? WHERE id = ?", tasks.ReadyPathChosen, taskNum); err != nil {
			return err
		}
		return recordFields(ctx, tx, taskNum, 0, task.Step+1, tasks.EventKind(tasks.Ready), map[string]string{"reason": tasks.ReadyPathChosen}, s.nowMillis())
	})
}

// AnswerQuestion records the answer to question number of a task and readies the
// task at the step that asked.
func (s *Store) AnswerQuestion(ctx context.Context, id string, number int, answer json.RawMessage) error {
	taskNum, err := parseID(taskPrefix, id)
	if err != nil {
		return err
	}
	return s.write(ctx, func(tx *sql.Tx) error {
		task, err := getTask(ctx, tx, taskNum)
		if err != nil {
			return err
		}
		var answered int
		if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM events WHERE task_id = ? AND kind = ?", taskNum, tasks.QuestionAnswered).Scan(&answered); err != nil {
			return err
		}
		if task.Status != tasks.Paused || task.Reason != tasks.PauseAnswerNeeded || number != answered+1 {
			return storage.Describe(storage.ErrConflict, "task %s is %s and does not wait for the answer to question %d", id, task.Status, number)
		}
		now := s.nowMillis()
		if err := record(ctx, tx, taskNum, 0, task.Step, tasks.QuestionAnswered, answer, now); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "UPDATE tasks SET status = 'ready', reason = ? WHERE id = ?", tasks.ReadyAnswered, taskNum); err != nil {
			return err
		}
		return recordFields(ctx, tx, taskNum, 0, task.Step, tasks.EventKind(tasks.Ready), map[string]string{"reason": tasks.ReadyAnswered}, now)
	})
}

// LoginPaused returns the paused tasks that wait for a provider login, oldest first.
func (s *Store) LoginPaused(ctx context.Context) ([]tasks.Task, error) {
	rows, err := s.readDB.QueryContext(ctx, "SELECT "+taskColumns+" FROM tasks t LEFT JOIN slots sl ON sl.task_id = t.id WHERE t.status = 'paused' AND t.reason = ? ORDER BY t.id", tasks.PauseLoginRequired)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	waiting := []tasks.Task{}
	for rows.Next() {
		task, err := scanTask(rows)
		if err != nil {
			return nil, err
		}
		waiting = append(waiting, task)
	}
	return waiting, rows.Err()
}

// DuePaused returns paused tasks whose resume time has come, oldest first.
func (s *Store) DuePaused(ctx context.Context, now time.Time) ([]tasks.Task, error) {
	rows, err := s.readDB.QueryContext(ctx, "SELECT "+taskColumns+" FROM tasks t INDEXED BY tasks_due_paused LEFT JOIN slots sl ON sl.task_id = t.id WHERE t.status = 'paused' AND t.resume_at <= ? ORDER BY t.resume_at, t.id", now.UTC().UnixMilli())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var due []tasks.Task
	for rows.Next() {
		task, err := scanTask(rows)
		if err != nil {
			return nil, err
		}
		due = append(due, task)
	}
	return due, rows.Err()
}

// ReadyPaused moves a paused task to ready, keeping its session and step.
func (s *Store) ReadyPaused(ctx context.Context, id string) error {
	taskNum, err := parseID(taskPrefix, id)
	if err != nil {
		return err
	}
	return s.write(ctx, func(tx *sql.Tx) error {
		task, err := getTask(ctx, tx, taskNum)
		if err != nil {
			return err
		}
		if task.Status != tasks.Paused || slices.Contains([]string{tasks.PauseConfigChanged, tasks.PauseDecisionNeeded, tasks.PauseAnswerNeeded, tasks.PauseStartApproval}, task.Reason) {
			return storage.Describe(storage.ErrConflict, "task %s is %s (%s), not paused for a limit or login", id, task.Status, task.Reason)
		}
		readyReason := tasks.ReadyQuotaElapsed
		switch task.Reason {
		case tasks.PauseLoginRequired:
			readyReason = tasks.ReadyLoginResumed
		case tasks.PauseBudget:
			readyReason = "budget_reset"
		}
		return readyPaused(ctx, tx, task, map[string]string{"reason": readyReason}, s.nowMillis())
	})
}

// Repin moves a task that can be repinned to revision and readies it, keeping its
// step, workspace and provider session.
func (s *Store) Repin(ctx context.Context, id, revision string) (tasks.Task, error) {
	taskNum, err := parseID(taskPrefix, id)
	if err != nil {
		return tasks.Task{}, err
	}
	var task tasks.Task
	err = s.write(ctx, func(tx *sql.Tx) error {
		held, err := getTask(ctx, tx, taskNum)
		if err != nil {
			return err
		}
		if !held.CanRepin() {
			return storage.Describe(storage.ErrConflict, "task %s is %s and not held for a repin", id, held.Status)
		}
		if err := repinTask(ctx, tx, held, revision, true, nil, s.nowMillis()); err != nil {
			return err
		}
		task, err = getTask(ctx, tx, taskNum)
		return err
	})
	return task, err
}

func repinTask(ctx context.Context, tx *sql.Tx, task tasks.Task, revision string, wake bool, quotas []storage.ProviderQuota, now int64) error {
	if _, err := tx.ExecContext(ctx, "UPDATE tasks SET revision_id = ? WHERE id = ?", revision, task.Seq); err != nil {
		return err
	}
	fields := map[string]any{"from": task.Revision, "to": revision}
	if len(quotas) > 0 {
		fields["quotas"] = quotas
	}
	data, err := json.Marshal(fields)
	if err != nil {
		return err
	}
	if err := record(ctx, tx, task.Seq, 0, task.Step, tasks.TaskRepinned, data, now); err != nil || !wake {
		return err
	}
	reason := "repinned"
	if task.Reason != tasks.PauseConfigChanged {
		reason = tasks.ReadyLimitSkipped
	}
	return readyPaused(ctx, tx, task, map[string]string{"reason": reason}, now)
}

func readyPaused(ctx context.Context, tx *sql.Tx, task tasks.Task, fields any, now int64) error {
	data, err := json.Marshal(fields)
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "UPDATE tasks SET status = 'ready', reason = '', resume_at = NULL WHERE id = ?", task.Seq); err != nil {
		return err
	}
	return record(ctx, tx, task.Seq, 0, task.Step, tasks.EventKind(tasks.Ready), data, now)
}

const quotaProvider = "COALESCE(json_extract(e.data, '$.provider'), u.provider, '')"

const quotaPauses = `
 FROM tasks t INDEXED BY tasks_due_paused
 JOIN attempts a ON a.id = (SELECT id FROM attempts WHERE task_id=t.id ORDER BY attempt_no DESC LIMIT 1)
 JOIN events e ON e.seq = (SELECT seq FROM events WHERE attempt_id=a.id AND kind='paused' AND ephemeral=0 ORDER BY seq DESC LIMIT 1)
 LEFT JOIN step_usage u ON u.attempt_id=a.id AND u.seq=(SELECT MAX(seq) FROM step_usage WHERE attempt_id=a.id)
 AND u.step = COALESCE((SELECT f.step FROM events f WHERE f.attempt_id=a.id AND f.kind='fix_attempt_started' AND f.seq < e.seq AND NOT EXISTS (SELECT 1 FROM events c WHERE c.attempt_id=a.id AND c.kind='fix_attempt_completed' AND c.seq > f.seq AND c.seq < e.seq) ORDER BY f.seq DESC LIMIT 1), e.step)`

// QuotaWaits returns active provider waits, including exhausted profiles with alternatives.
func (s *Store) QuotaWaits(ctx context.Context, now time.Time, id string) ([]storage.QuotaWait, error) {
	query := `SELECT t.id, t.revision_id, ` + quotaProvider + `, e.seq, e.created_at, t.resume_at,
		COALESCE(json_extract(e.data, '$.limits'), '[]'),
		COALESCE((SELECT json_extract(r.data, '$.reason') = ?
			FROM events r WHERE r.task_id = t.id AND r.step = t.step AND r.seq < e.seq AND r.kind = 'ready'
			AND json_extract(r.data, '$.reason') IN (?, ?) ORDER BY r.seq DESC LIMIT 1), 0)
		` + quotaPauses + `
		WHERE t.status = 'paused' AND t.resume_at > ? AND t.reason IN ('provider_limit', 'retry_window')`
	args := []any{storage.QuotaRecovered, storage.QuotaRecovered, tasks.ReadyQuotaElapsed, now.UnixMilli()}
	if id != "" {
		taskNum, err := parseID(taskPrefix, id)
		if err != nil {
			return nil, err
		}
		query += " AND t.id = ?"
		args = append(args, taskNum)
	}
	rows, err := s.readDB.QueryContext(ctx, query+" ORDER BY t.id", args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var waits []storage.QuotaWait
	for rows.Next() {
		var wait storage.QuotaWait
		var taskNum, refused, renews int64
		var limits string
		if err := rows.Scan(&taskNum, &wait.Revision, &wait.Provider, &wait.Event, &refused, &renews, &limits, &wait.Guarded); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(limits), &wait.Limits); err != nil {
			return nil, fmt.Errorf("read quota windows of task %d: %w", taskNum, err)
		}
		wait.Task = formatID(taskPrefix, taskNum)
		wait.RefusedAt, wait.RenewsAt = time.UnixMilli(refused).UTC(), time.UnixMilli(renews).UTC()
		waits = append(waits, wait)
	}
	return waits, rows.Err()
}

// ReadyQuota moves matching pauses to ready through the usual transition.
func (s *Store) ReadyQuota(ctx context.Context, provider string, readAt time.Time, waits []storage.QuotaWait) ([]string, error) {
	var released []string
	err := s.writeIf(ctx, func(tx *sql.Tx) (bool, error) {
		now := s.nowMillis()
		for _, wait := range waits {
			if wait.Guarded || readAt.UnixMilli() <= wait.RefusedAt.UnixMilli() || wait.RenewsAt.UnixMilli() <= now {
				continue
			}
			taskNum, err := parseID(taskPrefix, wait.Task)
			if err != nil {
				return false, err
			}
			task, err := getTask(ctx, tx, taskNum)
			if err != nil {
				return false, err
			}
			if task.Status != tasks.Paused || task.Revision != wait.Revision || !task.ResumeAt.Equal(wait.RenewsAt) ||
				(task.Reason != tasks.PauseProviderLimit && task.Reason != tasks.PauseRetryWindow) {
				continue
			}
			var event int64
			if err := tx.QueryRowContext(ctx, "SELECT MAX(seq) FROM events WHERE task_id = ? AND kind = 'paused'", taskNum).Scan(&event); err != nil {
				return false, err
			}
			if event != wait.Event {
				continue
			}
			recovery := storage.QuotaRecovery{Reason: storage.QuotaRecovered, Provider: provider, ReadAt: readAt, RenewsAt: wait.RenewsAt}
			for _, limit := range wait.Limits {
				if limit.Provider != provider && limit.RenewsAt.UnixMilli() > now {
					recovery.Limits = append(recovery.Limits, limit)
				}
			}
			if err := readyPaused(ctx, tx, task, recovery, now); err != nil {
				return false, err
			}
			released = append(released, wait.Task)
		}
		return len(released) > 0, nil
	})
	if err != nil {
		return nil, err
	}
	return released, nil
}

// ActiveProviderQuotas returns active single-model profile pauses for status reporting.
func (s *Store) ActiveProviderQuotas(ctx context.Context, now time.Time) ([]storage.ProviderQuota, error) {
	rows, err := s.readDB.QueryContext(ctx, `SELECT `+quotaProvider+`, COALESCE(json_extract(e.data, '$.model'), u.model, ''),
 COALESCE(json_extract(e.data, '$.quota_reason'), 'quota_limit'), e.created_at, t.resume_at, e.seq`+quotaPauses+`
 WHERE t.status='paused' AND t.reason <> 'budget' AND t.resume_at > ? AND json_type(e.data, '$.exhausted') IS NULL`, now.UTC().UnixMilli())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	type winner struct {
		quota storage.ProviderQuota
		seq   int64
	}
	winners := map[[2]string]winner{}
	for rows.Next() {
		var q storage.ProviderQuota
		var exhausted, renews, seq int64
		if err := rows.Scan(&q.Provider, &q.Model, &q.Reason, &exhausted, &renews, &seq); err != nil {
			return nil, err
		}
		switch q.Provider {
		case "codex", "claude", "antigravity", "fake":
		default:
			continue
		}
		q.ExhaustedAt, q.RenewsAt = time.UnixMilli(exhausted).UTC(), time.UnixMilli(renews).UTC()
		key := [2]string{q.Provider, q.Model}
		old, ok := winners[key]
		if !ok || q.RenewsAt.After(old.quota.RenewsAt) || (q.RenewsAt.Equal(old.quota.RenewsAt) && seq > old.seq) {
			winners[key] = winner{q, seq}
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out := []storage.ProviderQuota{}
	for _, id := range []string{"codex", "claude", "antigravity", "fake"} {
		start := len(out)
		for key, w := range winners {
			if key[0] == id {
				out = append(out, w.quota)
			}
		}
		slices.SortFunc(out[start:], func(a, b storage.ProviderQuota) int {
			return strings.Compare(a.Model, b.Model)
		})
	}
	return out, nil
}

// RecordContinuation commits the next invocation's authorization together with
// the prior invocation's usage. The count of committed step_continued events
// for the task step is the durable budget, so it survives attempts and pauses.
func (s *Store) RecordContinuation(ctx context.Context, id, attempt string, step, limit int, next storage.Continuation, usage storage.StepUsage) error {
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
		switch task.Status {
		case tasks.Cancelling:
			return storage.ErrCancelRequested
		case tasks.Running:
		default:
			return fmt.Errorf("%w: task %s is %s", storage.ErrConflict, id, task.Status)
		}
		var used int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM events WHERE task_id = ? AND kind = ? AND step = ?`,
			taskNum, tasks.StepContinued, step).Scan(&used); err != nil {
			return err
		}
		if used >= limit {
			return storage.ErrContinueLimit
		}
		if err := insertStepUsage(ctx, tx, taskNum, attemptNum, usage); err != nil {
			return err
		}
		data, err := json.Marshal(struct {
			Step        string `json:"step"`
			Profile     string `json:"profile"`
			Provider    string `json:"provider"`
			Ordinal     int    `json:"ordinal"`
			FixAttempt  int    `json:"fix_attempt"`
			PreviousLog string `json:"previous_log"`
		}{next.StepID, next.Profile, next.Provider, used + 1, next.FixAttempt, next.PreviousLog})
		if err != nil {
			return err
		}
		return record(ctx, tx, taskNum, attemptNum, step, tasks.StepContinued, data, s.nowMillis())
	})
}
