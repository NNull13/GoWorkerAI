package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"

	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
)

// Pause stops dispatch until Resume. Claims already granted keep running.
func (s *Store) Pause(ctx context.Context, source, reason string) error {
	return s.writeIf(ctx, func(tx *sql.Tx) (bool, error) {
		now := s.nowMillis()
		result, err := tx.ExecContext(ctx, "UPDATE hub_state SET paused = 1, updated_at = ? WHERE paused = 0", now)
		if err != nil {
			return false, err
		}
		changed, err := result.RowsAffected()
		if err != nil || changed == 0 {
			return false, err
		}
		return true, recordFields(ctx, tx, 0, 0, 0, tasks.HubPaused, map[string]string{"source": source, "reason": reason}, now)
	})
}

// Resume lifts the dispatch pause after the operator has reconciled the process and workspace.
func (s *Store) Resume(ctx context.Context) error {
	return s.writeIf(ctx, func(tx *sql.Tx) (bool, error) {
		now := s.nowMillis()
		result, err := tx.ExecContext(ctx, "UPDATE hub_state SET paused = 0, updated_at = ? WHERE paused = 1", now)
		if err != nil {
			return false, err
		}
		changed, err := result.RowsAffected()
		if err != nil || changed == 0 {
			return false, err
		}
		return true, record(ctx, tx, 0, 0, 0, tasks.HubResumed, nil, now)
	})
}

// Recover interrupts orphaned running or cancelling attempts and durably pauses dispatch.
// Call it only after taking the daemon lock.
func (s *Store) Recover(ctx context.Context) error {
	return s.writeIf(ctx, func(tx *sql.Tx) (bool, error) {
		return eachOrphan(ctx, tx, func(task tasks.Task, attemptNum int64) error {
			if task.Status == tasks.Running {
				sending, err := sendingWork(ctx, tx, task)
				if err != nil {
					return err
				}
				if sending {
					return s.requeue(ctx, tx, task, attemptNum, true)
				}
			}
			return s.finish(ctx, tx, task, attemptNum, tasks.Interrupted, "orphaned_attempt", tasks.Delivery{}, storage.HoldAll)
		})
	})
}

// ResumeOrphans readies orphaned running attempts at their step and cancels
// the cancelling ones. Call it only after taking the daemon lock and ending
// what the previous daemon left running.
func (s *Store) ResumeOrphans(ctx context.Context, limit int) error {
	return s.writeIf(ctx, func(tx *sql.Tx) (bool, error) {
		return eachOrphan(ctx, tx, func(task tasks.Task, attemptNum int64) error {
			if task.Status == tasks.Cancelling {
				return s.finish(ctx, tx, task, attemptNum, tasks.Cancelled, "cancel_requested", tasks.Delivery{}, storage.HoldAll)
			}
			sending, err := sendingWork(ctx, tx, task)
			if err != nil {
				return err
			}
			if sending {
				return s.requeue(ctx, tx, task, attemptNum, true)
			}
			var cuts int
			if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM events WHERE task_id = ? AND kind = ?
				AND json_extract(data, '$.orphaned') AND seq > (
					SELECT COALESCE(MAX(seq), 0) FROM events WHERE task_id = ? AND kind IN (?, ?, ?))`,
				task.Seq, tasks.Ready, task.Seq, tasks.StepCompleted, tasks.StepDecided, tasks.StepSkipped).Scan(&cuts); err != nil {
				return err
			}
			if cuts >= limit {
				reason := fmt.Sprintf("the daemon was killed %d times during this step", cuts+1)
				return s.finish(ctx, tx, task, attemptNum, tasks.Interrupted, reason, tasks.Delivery{}, storage.HoldProject)
			}
			return s.requeue(ctx, tx, task, attemptNum, true)
		})
	})
}

// sendingWork recognizes a durable send step with no provider process or
// uncertain effect to reconcile.
func sendingWork(ctx context.Context, tx *sql.Tx, task tasks.Task) (bool, error) {
	var sending bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM events
  WHERE task_id = ?1 AND kind = ?2 AND step = ?3 AND ephemeral = 0
  AND seq > (SELECT COALESCE(MAX(seq), 0) FROM events WHERE task_id = ?1
  AND kind IN (?, ?, ?) AND ephemeral = 0))`,
		task.Seq, tasks.WorkflowSending, task.Step, tasks.StepCompleted, tasks.StepDecided, tasks.StepSkipped).Scan(&sending)
	return sending, err
}

// eachOrphan calls end with every running or cancelling task and its open
// attempt, oldest first, and reports whether there was any.
func eachOrphan(ctx context.Context, tx *sql.Tx, end func(task tasks.Task, attemptNum int64) error) (bool, error) {
	rows, err := tx.QueryContext(ctx, `SELECT `+taskColumns+` `+taskFrom+` WHERE t.status IN ('running', 'cancelling') ORDER BY t.id`)
	if err != nil {
		return false, err
	}
	var found []tasks.Task
	for rows.Next() {
		task, err := scanTask(rows)
		if err != nil {
			rows.Close()
			return false, err
		}
		found = append(found, task)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return false, err
	}
	rows.Close()
	for _, task := range found {
		attemptNum, err := parseID(attemptPrefix, task.AttemptID)
		if err != nil {
			return false, fmt.Errorf("orphaned task %s has no valid lease: %w", task.ID, err)
		}
		if err := end(task, attemptNum); err != nil {
			return false, err
		}
	}
	return len(found) > 0, nil
}

// HubStatus reads queue and dispatch state in one SQLite snapshot.
// ActiveTasks lists slot holders in ascending slot order and is never nil.
// Held and Full are sorted by project and never nil. Retained is sorted by task.
func (s *Store) HubStatus(ctx context.Context) (storage.HubStatus, error) {
	var status storage.HubStatus
	var holders, pause, held, full, retained string
	var autonomy bool
	var by, reason string
	err := s.readDB.QueryRowContext(ctx, `SELECT paused,
		(SELECT COALESCE(json_group_array(task_id), '[]') FROM (SELECT task_id FROM slots ORDER BY slot_id)),
		max_slots,
		(SELECT COUNT(*) FROM tasks WHERE status = 'queued'), active_revision_id,
		CASE WHEN paused THEN COALESCE((SELECT data FROM events WHERE kind = 'hub_paused' ORDER BY seq DESC LIMIT 1), '{}') ELSE '{}' END,
		autonomy_paused, autonomy_by, autonomy_why, start_approval,
		(SELECT COALESCE(json_group_array(json_object('project', project, 'id', id)), '[]') FROM (
			SELECT project, id FROM tasks held INDEXED BY tasks_unreconciled
			WHERE status = 'interrupted' AND reconciled_at IS NULL AND NOT `+taskOnlyInterruption+` ORDER BY project, id)),
		(SELECT COALESCE(json_group_array(id), '[]') FROM (
			SELECT id FROM tasks held INDEXED BY tasks_unreconciled
			WHERE status = 'interrupted' AND reconciled_at IS NULL AND `+taskOnlyInterruption+` ORDER BY id)),
		(SELECT COALESCE(json_group_array(json_object('project', project, 'limit', places, 'waiting', waiting, 'id', id, 'status', status)), '[]') FROM (
			SELECT queue.project, queue.places, queue.waiting, holder.id, holder.status FROM (
				SELECT t.project, COUNT(*) AS waiting,
					COALESCE((SELECT max_parallel FROM project_dispatch_limits WHERE project = t.project), 1) AS places
				FROM tasks t WHERE t.status = 'queued' OR (t.status = 'ready' AND t.reason IN (?, ?)) GROUP BY t.project
			) queue JOIN tasks holder ON holder.project = queue.project AND `+holdsProject+`
			WHERE (SELECT COUNT(*) FROM tasks unfinished WHERE unfinished.project = queue.project AND `+holdsProject+`) >= queue.places
			ORDER BY queue.project, holder.id))
		FROM hub_state`, tasks.ReadyPathChosen, tasks.ReadyAnswered).Scan(&status.Paused, &holders, &status.MaxSlots, &status.Queued, &status.Revision, &pause,
		&autonomy, &by, &reason, &status.StartApproval, &held, &retained, &full)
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
	var retainedIDs []int64
	if err := json.Unmarshal([]byte(retained), &retainedIDs); err != nil {
		return status, fmt.Errorf("decode retained tasks: %w", err)
	}
	for _, id := range retainedIDs {
		status.Retained = append(status.Retained, formatID(taskPrefix, id))
	}
	status.Full, err = fullProjects(full)
	return status, err
}

// fullProjects groups by project the tasks that take a place, which come sorted
// by project.
func fullProjects(holders string) ([]storage.FullProject, error) {
	var rows []struct {
		Project        string
		Limit, Waiting int
		ID             int64
		Status         tasks.Status
	}
	if err := json.Unmarshal([]byte(holders), &rows); err != nil {
		return nil, fmt.Errorf("decode full projects: %w", err)
	}
	full := []storage.FullProject{}
	for _, row := range rows {
		if n := len(full); n == 0 || full[n-1].Project != row.Project {
			full = append(full, storage.FullProject{Project: row.Project, MaxParallel: row.Limit, Waiting: row.Waiting, AwaitingApproval: []string{}})
		}
		last := &full[len(full)-1]
		id := formatID(taskPrefix, row.ID)
		last.Tasks = append(last.Tasks, id)
		if row.Status == tasks.AwaitingApproval {
			last.AwaitingApproval = append(last.AwaitingApproval, id)
		}
	}
	return full, nil
}
