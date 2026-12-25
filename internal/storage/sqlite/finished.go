package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
)

// nextFinished chooses the first task that ended between two events. A trigger
// asks it each second, so it reads the events since the last time and not the
// tasks of the workflow, which grow.
const nextFinished = `WHERE t.id = (SELECT e.task_id FROM events e CROSS JOIN tasks ended ON ended.id = e.task_id
	WHERE e.seq > ? AND e.seq <= ? AND e.ephemeral = 0 AND e.kind = ended.status
		AND ended.workflow = ? AND ended.project = ? AND ended.status IN (SELECT value FROM json_each(?))
	ORDER BY e.seq LIMIT 1)`

// NextFinished returns the first task that ended after cursor and fits the
// filter, or an empty one and the cursor up to which there is none. A cursor is
// the ID of a task that ended or the sequence of an event.
func (s *Store) NextFinished(ctx context.Context, filter storage.FinishedFilter, cursor string) (storage.FinishedTask, string, error) {
	statuses, err := json.Marshal(filter.Statuses)
	if err != nil {
		return storage.FinishedTask{}, "", err
	}
	after, err := strconv.ParseInt(cursor, 10, 64)
	if err != nil {
		id, err := parseID(taskPrefix, cursor)
		if err != nil {
			return storage.FinishedTask{}, "", err
		}
		// A task ends once, and what follows it, such as its delivery, is not its end.
		if err := s.readDB.QueryRowContext(ctx, `SELECT e.seq FROM events e JOIN tasks t ON t.id = e.task_id
			WHERE e.task_id = ? AND e.ephemeral = 0 AND e.kind = t.status ORDER BY e.seq LIMIT 1`, id).Scan(&after); err != nil {
			return storage.FinishedTask{}, "", findError(err)
		}
	}
	// Events are written one transaction at a time, so none appears later before this one.
	var end int64
	if err := s.readDB.QueryRowContext(ctx, "SELECT COALESCE(MAX(seq), 0) FROM events").Scan(&end); err != nil {
		return storage.FinishedTask{}, "", err
	}
	found, err := s.finishedTasks(ctx, nextFinished, after, end, filter.Workflow, filter.Project, string(statuses))
	if err != nil {
		return storage.FinishedTask{}, "", err
	}
	if len(found) == 0 {
		return storage.FinishedTask{}, strconv.FormatInt(max(after, end), 10), nil
	}
	return found[0], "", nil
}

// RecentFinished returns the last tasks that ended and fit the filter, newest first.
func (s *Store) RecentFinished(ctx context.Context, filter storage.FinishedFilter, count int) ([]storage.FinishedTask, error) {
	statuses, err := json.Marshal(filter.Statuses)
	if err != nil {
		return nil, err
	}
	return s.finishedTasks(ctx, `WHERE t.workflow = ? AND t.project = ? AND t.status IN (SELECT value FROM json_each(?))
		ORDER BY t.finished_at DESC, t.id DESC LIMIT ?`, filter.Workflow, filter.Project, string(statuses), count)
}

// endedSince chooses the tasks of WorkSince.
const endedSince = "(SELECT id FROM tasks WHERE finished_at >= ?)"

// WorkSince returns the tasks that ended at or after since, oldest first, each
// with its events of the given kinds, which must be milestones, and its usage rows.
func (s *Store) WorkSince(ctx context.Context, since time.Time, kinds ...tasks.EventKind) ([]storage.TaskWork, error) {
	from := since.UTC().UnixMilli()
	ended, err := s.finishedTasks(ctx, "WHERE t.finished_at >= ? ORDER BY t.finished_at, t.id", from)
	if err != nil {
		return nil, err
	}
	work := make([]storage.TaskWork, len(ended))
	byID := make(map[string]*storage.TaskWork, len(ended))
	for i, task := range ended {
		work[i].Task, work[i].EndedAt = task.Task, task.At
		byID[task.Task.ID] = &work[i]
	}
	names, err := json.Marshal(kinds)
	if err != nil {
		return nil, err
	}
	rows, err := s.readDB.QueryContext(ctx, `SELECT task_id, seq, kind, step, data, created_at FROM events
		WHERE task_id IN `+endedSince+` AND ephemeral = 0 AND kind IN (SELECT value FROM json_each(?))
		ORDER BY task_id, seq`, from, string(names))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var taskNum, at int64
		var data string
		var event tasks.Event
		if err := rows.Scan(&taskNum, &event.Seq, &event.Kind, &event.Step, &data, &at); err != nil {
			return nil, err
		}
		event.Data, event.At = json.RawMessage(data), time.UnixMilli(at).UTC()
		// A task that ended after the first query is not in the list yet.
		if task := byID[formatID(taskPrefix, taskNum)]; task != nil {
			task.Events = append(task.Events, event)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	err = eachStepUsage(ctx, s.readDB, func(taskNum int64, u storage.StepUsage) {
		if task := byID[formatID(taskPrefix, taskNum)]; task != nil {
			task.Steps = append(task.Steps, u)
		}
	}, "WHERE u.task_id IN "+endedSince+" ORDER BY u.task_id, a.attempt_no, u.seq", from)
	return work, err
}

func (s *Store) finishedTasks(ctx context.Context, where string, args ...any) ([]storage.FinishedTask, error) {
	rows, err := s.readDB.QueryContext(ctx, "SELECT "+taskColumns+", t.finished_at "+taskFrom+" "+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var found []storage.FinishedTask
	for rows.Next() {
		var at int64
		task, err := scanTask(rows, &at)
		if err != nil {
			return nil, err
		}
		found = append(found, storage.FinishedTask{Task: task, At: time.UnixMilli(at).UTC()})
	}
	return found, rows.Err()
}

// LedTo reports whether a trigger led to a task: it started the task, one of
// its parents, or a task whose end started one of those.
func (s *Store) LedTo(ctx context.Context, trigger, taskID string) (bool, error) {
	id, err := parseID(taskPrefix, taskID)
	if err != nil {
		return false, err
	}
	// A task that the end of another one started has the key trig/TRIGGER/t_N, where
	// N starts right after as many characters as its source, trigger/TRIGGER, has.
	var led bool
	err = s.readDB.QueryRowContext(ctx, `WITH RECURSIVE line(id, source, key, parent) AS (
			SELECT id, source, request_key, parent_task_id FROM tasks WHERE id = ?
			UNION
			SELECT t.id, t.source, t.request_key, t.parent_task_id FROM line JOIN tasks t ON t.id < line.id AND t.id IN (line.parent,
				CASE WHEN line.source LIKE 'trigger/%' AND substr(line.key, length(line.source) - 2, 3) = '/t_'
					THEN CAST(substr(line.key, length(line.source) + 1) AS INTEGER) END)
		)
		SELECT EXISTS (SELECT 1 FROM line WHERE source = ?)`, id, "trigger/"+trigger).Scan(&led)
	return led, err
}

// finishedStart is the first cursor of a trigger that waits for tasks to end:
// only what ends from now on counts.
func finishedStart(ctx context.Context, tx *sql.Tx, sourceKey string) (string, bool, error) {
	if !strings.HasPrefix(sourceKey, "workflow/") {
		return "", false, nil
	}
	var seq int64
	err := tx.QueryRowContext(ctx, "SELECT seq FROM events ORDER BY seq DESC LIMIT 1").Scan(&seq)
	if errors.Is(err, sql.ErrNoRows) {
		err = nil
	}
	return strconv.FormatInt(seq, 10), true, err
}
