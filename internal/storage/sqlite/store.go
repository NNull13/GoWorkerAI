// Package sqlite persists run state and its audit trail in SQLite.
package sqlite

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"

	"github.com/NNull13/GoWorkerAI/internal/storage"
	"github.com/NNull13/GoWorkerAI/internal/tasks"
	"github.com/google/uuid"

	_ "modernc.org/sqlite"
)

// Store implements storage.Store on top of SQLite.
type Store struct {
	db           *sql.DB
	readDB       *sql.DB
	now          func() time.Time
	notify       atomic.Pointer[func()]
	scopedNotify atomic.Pointer[func([]string)]
}

var _ storage.Store = (*Store)(nil)

const schema = `
CREATE TABLE IF NOT EXISTS revisions (
	id TEXT PRIMARY KEY,
	data BLOB NOT NULL,
	created_at INTEGER NOT NULL
);

CREATE TABLE IF NOT EXISTS hub (
	id INTEGER PRIMARY KEY CHECK (id = 1),
	revision TEXT REFERENCES revisions(id),
	paused INTEGER NOT NULL DEFAULT 0 CHECK (paused IN (0, 1))
);
INSERT OR IGNORE INTO hub (id) VALUES (1);

CREATE TABLE IF NOT EXISTS tasks (
	seq INTEGER PRIMARY KEY AUTOINCREMENT,
	id TEXT GENERATED ALWAYS AS (printf('t_%04d', seq)) STORED UNIQUE,
	revision TEXT NOT NULL REFERENCES revisions(id),
	workflow TEXT NOT NULL,
	project TEXT NOT NULL,
	inputs BLOB NOT NULL,
	request_key TEXT UNIQUE,
	signature TEXT NOT NULL,
	status TEXT NOT NULL DEFAULT 'queued' CHECK (status IN (
		'queued', 'running', 'cancelling', 'awaiting_approval', 'ready',
		'succeeded', 'failed', 'cancelled', 'interrupted'
	)),
	step INTEGER NOT NULL DEFAULT 0 CHECK (step >= 0),
	attempt_id TEXT REFERENCES attempts(id),
	reason TEXT NOT NULL DEFAULT '',
	CHECK ((attempt_id IS NOT NULL) = (status IN ('running', 'cancelling')))
);
CREATE UNIQUE INDEX IF NOT EXISTS one_active_task ON tasks ((1))
	WHERE status IN ('running', 'cancelling', 'awaiting_approval', 'ready');
CREATE INDEX IF NOT EXISTS task_queue ON tasks (status, seq);

CREATE TABLE IF NOT EXISTS attempts (
	id TEXT PRIMARY KEY,
	task_id TEXT NOT NULL REFERENCES tasks(id),
	first_step INTEGER NOT NULL,
	opened_at INTEGER NOT NULL,
	closed_at INTEGER,
	outcome TEXT
);
CREATE UNIQUE INDEX IF NOT EXISTS one_open_attempt ON attempts (task_id)
	WHERE closed_at IS NULL;

CREATE TABLE IF NOT EXISTS approvals (
	seq INTEGER PRIMARY KEY AUTOINCREMENT,
	id TEXT GENERATED ALWAYS AS (printf('ap_%04d', seq)) STORED UNIQUE,
	task_id TEXT NOT NULL REFERENCES tasks(id),
	attempt_id TEXT NOT NULL REFERENCES attempts(id),
	step INTEGER NOT NULL,
	subject_hash TEXT NOT NULL,
	subject BLOB NOT NULL,
	state TEXT NOT NULL DEFAULT 'pending' CHECK (state IN (
		'pending', 'approved', 'rejected', 'expired', 'cancelled', 'superseded'
	)),
	expires_at INTEGER NOT NULL
);
CREATE UNIQUE INDEX IF NOT EXISTS one_pending_approval ON approvals (task_id)
	WHERE state = 'pending';

CREATE TABLE IF NOT EXISTS events (
	seq INTEGER PRIMARY KEY AUTOINCREMENT,
	task_id TEXT NOT NULL REFERENCES tasks(id),
	kind TEXT NOT NULL,
	step INTEGER NOT NULL,
	data BLOB NOT NULL,
	created_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS task_events ON events (task_id, seq);
`

// migrateV4 rebuilds tasks to add the paused_quota status with its resume time
// and provider session, and creates the per-attempt usage table.
const migrateV4 = `
PRAGMA defer_foreign_keys = ON;
CREATE TEMP TABLE tasks_saved AS SELECT * FROM tasks;
CREATE TEMP TABLE tasks_sequence AS SELECT seq FROM sqlite_sequence WHERE name = 'tasks';
DROP TABLE tasks;
CREATE TABLE tasks (
	seq INTEGER PRIMARY KEY AUTOINCREMENT,
	id TEXT GENERATED ALWAYS AS (printf('t_%04d', seq)) STORED UNIQUE,
	revision TEXT NOT NULL REFERENCES revisions(id),
	workflow TEXT NOT NULL,
	project TEXT NOT NULL,
	inputs BLOB NOT NULL,
	request_key TEXT UNIQUE,
	signature TEXT NOT NULL,
	status TEXT NOT NULL DEFAULT 'queued' CHECK (status IN (
		'queued', 'running', 'cancelling', 'awaiting_approval', 'ready',
		'succeeded', 'failed', 'cancelled', 'interrupted', 'paused_quota'
	)),
	step INTEGER NOT NULL DEFAULT 0 CHECK (step >= 0),
	attempt_id TEXT REFERENCES attempts(id),
	reason TEXT NOT NULL DEFAULT '',
	delivered_branch TEXT,
	delivered_commit TEXT,
	resume_at INTEGER,
	session_id TEXT,
	CHECK ((attempt_id IS NOT NULL) = (status IN ('running', 'cancelling')))
);
INSERT INTO tasks (seq, revision, workflow, project, inputs, request_key, signature,
		status, step, attempt_id, reason, delivered_branch, delivered_commit)
	SELECT seq, revision, workflow, project, inputs, request_key, signature,
		status, step, attempt_id, reason, delivered_branch, delivered_commit
	FROM tasks_saved ORDER BY seq;
INSERT INTO sqlite_sequence (name, seq)
	SELECT 'tasks', seq FROM tasks_sequence
	WHERE NOT EXISTS (SELECT 1 FROM sqlite_sequence WHERE name = 'tasks');
UPDATE sqlite_sequence SET seq = MAX(seq, (SELECT seq FROM tasks_sequence))
	WHERE name = 'tasks' AND EXISTS (SELECT 1 FROM tasks_sequence);
DROP TABLE tasks_saved;
DROP TABLE tasks_sequence;
CREATE UNIQUE INDEX one_active_task ON tasks ((1))
	WHERE status IN ('running', 'cancelling', 'awaiting_approval', 'ready');
CREATE INDEX task_queue ON tasks (status, seq);

CREATE TABLE usage (
	task_id TEXT NOT NULL REFERENCES tasks(id),
	attempt INTEGER NOT NULL,
	profile TEXT NOT NULL,
	provider TEXT NOT NULL,
	started_at INTEGER NOT NULL,
	duration_ms INTEGER NOT NULL,
	tokens_in INTEGER,
	tokens_out INTEGER,
	cached INTEGER,
	reasoning INTEGER,
	cost_micro_usd INTEGER,
	PRIMARY KEY (task_id, attempt)
);
CREATE INDEX usage_started ON usage (started_at);
PRAGMA user_version = 4;
`

// migrateV5 splits the single-active-task index into one running task overall
// and one open task per project, and rebuilds approvals to add the
// changes_requested state with the reviewer feedback, the provider session of
// the reviewed work, and the gate's revision limit.
const migrateV5 = `
CREATE TEMP TABLE approvals_saved AS SELECT * FROM approvals;
CREATE TEMP TABLE approvals_sequence AS SELECT seq FROM sqlite_sequence WHERE name = 'approvals';
DROP TABLE approvals;
CREATE TABLE approvals (
	seq INTEGER PRIMARY KEY AUTOINCREMENT,
	id TEXT GENERATED ALWAYS AS (printf('ap_%04d', seq)) STORED UNIQUE,
	task_id TEXT NOT NULL REFERENCES tasks(id),
	attempt_id TEXT NOT NULL REFERENCES attempts(id),
	step INTEGER NOT NULL,
	subject_hash TEXT NOT NULL,
	subject BLOB NOT NULL,
	state TEXT NOT NULL DEFAULT 'pending' CHECK (state IN (
		'pending', 'approved', 'rejected', 'expired', 'cancelled', 'superseded', 'changes_requested'
	)),
	expires_at INTEGER NOT NULL,
	feedback TEXT,
	session_id TEXT,
	max_revisions INTEGER NOT NULL DEFAULT 2
);
INSERT INTO approvals (seq, task_id, attempt_id, step, subject_hash, subject, state, expires_at)
	SELECT seq, task_id, attempt_id, step, subject_hash, subject, state, expires_at
	FROM approvals_saved ORDER BY seq;
INSERT INTO sqlite_sequence (name, seq)
	SELECT 'approvals', seq FROM approvals_sequence
	WHERE NOT EXISTS (SELECT 1 FROM sqlite_sequence WHERE name = 'approvals');
UPDATE sqlite_sequence SET seq = MAX(seq, (SELECT seq FROM approvals_sequence))
	WHERE name = 'approvals' AND EXISTS (SELECT 1 FROM approvals_sequence);
DROP TABLE approvals_saved;
DROP TABLE approvals_sequence;
CREATE UNIQUE INDEX one_pending_approval ON approvals (task_id)
	WHERE state = 'pending';

DROP INDEX one_active_task;
-- Schema 4 let paused tasks share a project with other open work. Requeue the
-- newer ones (they keep their session) so the per-project index can be built.
UPDATE tasks SET status = 'queued', resume_at = NULL
	WHERE status = 'paused_quota' AND EXISTS (
		SELECT 1 FROM tasks other WHERE other.project = tasks.project AND other.seq <> tasks.seq
			AND (other.status IN ('running', 'cancelling', 'awaiting_approval', 'ready')
				OR (other.status = 'paused_quota' AND other.seq < tasks.seq)));
CREATE UNIQUE INDEX one_running_task ON tasks ((1))
	WHERE status IN ('running', 'cancelling');
CREATE UNIQUE INDEX one_open_task_per_project ON tasks (project)
	WHERE status IN ('running', 'cancelling', 'awaiting_approval', 'ready', 'paused_quota');
PRAGMA user_version = 5;
`

// Open initializes a SQLite run store. The caller owns the daemon lock for path.
func Open(path string, clocks ...func() time.Time) (*Store, error) {
	options := url.Values{
		"_pragma": {"busy_timeout(5000)", "foreign_keys(1)", "synchronous(FULL)"},
		"_txlock": {"immediate"},
	}
	dsn := "file:" + uuid.NewString() + "?mode=memory&cache=shared&" + options.Encode()
	if path != ":memory:" {
		absolute, err := filepath.Abs(path)
		if err != nil {
			return nil, err
		}
		uri := url.URL{Scheme: "file", Path: absolute, RawQuery: options.Encode()}
		dsn = uri.String()
	}
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	s := &Store{db: db, now: time.Now}
	if len(clocks) > 0 && clocks[0] != nil {
		s.now = clocks[0]
	}
	ctx := context.Background()
	if _, err := db.ExecContext(ctx, "PRAGMA journal_mode = WAL"); err != nil {
		db.Close()
		return nil, fmt.Errorf("set journal mode: %w", err)
	}
	if err := s.write(ctx, func(tx *sql.Tx) error {
		var version int
		if err := tx.QueryRowContext(ctx, "PRAGMA user_version").Scan(&version); err != nil {
			return err
		}
		switch version {
		case 0:
			if _, err := tx.ExecContext(ctx, schema); err != nil {
				return err
			}
			fallthrough
		case 1:
			if _, err := tx.ExecContext(ctx, `
				ALTER TABLE tasks ADD COLUMN delivered_branch TEXT;
				ALTER TABLE tasks ADD COLUMN delivered_commit TEXT;
				PRAGMA user_version = 2;
			`); err != nil {
				return err
			}
			fallthrough
		case 2:
			// Keep sequence numbers and the allocation high-water mark across the
			// table rebuild, including stores with no remaining audit rows.
			if _, err := tx.ExecContext(ctx, `
				ALTER TABLE events RENAME TO events_v2;
				CREATE TABLE events (
					seq INTEGER PRIMARY KEY AUTOINCREMENT,
					task_id TEXT REFERENCES tasks(id),
					kind TEXT NOT NULL,
					step INTEGER NOT NULL,
					data BLOB NOT NULL,
					created_at INTEGER NOT NULL
				);
				INSERT INTO events SELECT * FROM events_v2;
				INSERT INTO sqlite_sequence (name, seq)
					SELECT 'events', seq FROM sqlite_sequence WHERE name = 'events_v2'
					AND NOT EXISTS (SELECT 1 FROM sqlite_sequence WHERE name = 'events');
				UPDATE sqlite_sequence SET seq = MAX(seq, (
					SELECT seq FROM sqlite_sequence WHERE name = 'events_v2'
				)) WHERE name = 'events'
					AND EXISTS (SELECT 1 FROM sqlite_sequence WHERE name = 'events_v2');
				DROP TABLE events_v2;
				CREATE INDEX task_events ON events (task_id, seq);
				PRAGMA user_version = 3;
			`); err != nil {
				return err
			}
			fallthrough
		case 3:
			// SQLite cannot change a CHECK constraint in place, so rebuild tasks.
			// Deferred foreign keys let the drop pass inside the transaction;
			// reinserting the rows resolves the references before commit.
			if _, err := tx.ExecContext(ctx, migrateV4); err != nil {
				return err
			}
			fallthrough
		case 4:
			if _, err := tx.ExecContext(ctx, migrateV5); err != nil {
				return err
			}
			fallthrough
		case 5:
			if _, err := tx.ExecContext(ctx, `CREATE INDEX approval_gate ON approvals (task_id, step, seq);
 CREATE INDEX approval_expiry ON approvals (expires_at) WHERE state = 'pending';
 CREATE INDEX attempt_task ON attempts (task_id);
 CREATE INDEX task_due_paused ON tasks (resume_at, seq) WHERE status = 'paused_quota';
 PRAGMA user_version = 6;`); err != nil {
				return err
			}
			return nil
		case 6:
			return nil
		default:
			return fmt.Errorf("unsupported store schema version %d", version)
		}
	}); err != nil {
		db.Close()
		return nil, fmt.Errorf("initialize run store: %w", err)
	}
	readOptions := url.Values{"_pragma": {"busy_timeout(5000)", "foreign_keys(1)", "query_only(1)"}}
	readDSN := "file:" + strings.Split(strings.TrimPrefix(dsn, "file:"), "?")[0] + "?mode=memory&cache=shared&" + readOptions.Encode()
	if path != ":memory:" {
		absolute, _ := filepath.Abs(path)
		readDSN = (&url.URL{Scheme: "file", Path: absolute, RawQuery: readOptions.Encode()}).String()
	}
	s.readDB, err = sql.Open("sqlite", readDSN)
	if err != nil {
		db.Close()
		return nil, err
	}
	s.readDB.SetMaxOpenConns(4)
	return s, nil
}

// Close closes the underlying SQLite database handle.
func (s *Store) Close() error {
	return errors.Join(s.readDB.Close(), s.db.Close())
}

// SetCommitNotifier installs a callback invoked after each successful write transaction.
func (s *Store) SetCommitNotifier(notify func()) {
	s.notify.Store(&notify)
}

func (s *Store) write(ctx context.Context, update func(*sql.Tx) error) error {
	return s.writeIf(ctx, func(tx *sql.Tx) (bool, error) {
		return true, update(tx)
	})
}

func (s *Store) writeIf(ctx context.Context, update func(*sql.Tx) (bool, error)) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	scoped := s.scopedNotify.Load()
	var before int64
	if scoped != nil {
		if err := tx.QueryRowContext(ctx, "SELECT COALESCE(MAX(seq), 0) FROM events").Scan(&before); err != nil {
			return err
		}
	}
	changed, err := update(tx)
	if err != nil || !changed {
		return err
	}
	var taskIDs []string
	if scoped != nil {
		rows, err := tx.QueryContext(ctx, "SELECT DISTINCT COALESCE(task_id, '') FROM events WHERE seq > ?", before)
		if err != nil {
			return err
		}
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return err
			}
			taskIDs = append(taskIDs, id)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return err
		}
		rows.Close()
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	if scoped != nil && *scoped != nil {
		(*scoped)(taskIDs)
	}
	if notify := s.notify.Load(); notify != nil && *notify != nil {
		(*notify)()
	}
	return nil
}

// Publish activates an immutable snapshot if the current revision matches expected.
// The value "none" requires that no revision is active.
func (s *Store) Publish(ctx context.Context, expected string, data []byte) (tasks.Revision, error) {
	digest := sha256.Sum256(data)
	revision := tasks.Revision{ID: hex.EncodeToString(digest[:]), Data: data}
	if expected == "none" {
		expected = ""
	}
	err := s.write(ctx, func(tx *sql.Tx) error {
		var active string
		if err := tx.QueryRowContext(ctx, "SELECT COALESCE(revision, '') FROM hub").Scan(&active); err != nil {
			return err
		}
		if active != expected {
			return fmt.Errorf("%w: expected revision %q, active revision %q", storage.ErrConflict, expected, active)
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO revisions (id, data, created_at)
			VALUES (?, ?, ?) ON CONFLICT (id) DO NOTHING`, revision.ID, data, timestamp()); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "UPDATE hub SET revision = ?", revision.ID); err != nil {
			return err
		}
		return recordFields(ctx, tx, tasks.Task{}, tasks.ConfigPublished, map[string]string{"revision": revision.ID})
	})
	if err != nil {
		return tasks.Revision{}, err
	}
	return revision, nil
}

// Active returns the currently active configuration revision.
func (s *Store) Active(ctx context.Context) (tasks.Revision, error) {
	return scanRevision(s.readDB.QueryRowContext(ctx, `SELECT revisions.id, revisions.data
		FROM hub JOIN revisions ON revisions.id = hub.revision`))
}

// Revision returns a stored immutable configuration revision by ID.
func (s *Store) Revision(ctx context.Context, id string) (tasks.Revision, error) {
	return scanRevision(s.readDB.QueryRowContext(ctx, "SELECT id, data FROM revisions WHERE id = ?", id))
}

func scanRevision(row *sql.Row) (tasks.Revision, error) {
	var revision tasks.Revision
	err := row.Scan(&revision.ID, &revision.Data)
	return revision, findError(err)
}

type taskQueryer interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

type scanner interface {
	Scan(...any) error
}

func findError(err error) error {
	if errors.Is(err, sql.ErrNoRows) {
		return storage.ErrNotFound
	}
	return err
}

func timestamp() int64 {
	return time.Now().UnixNano()
}

func record(ctx context.Context, tx *sql.Tx, task tasks.Task, kind tasks.EventKind, data json.RawMessage) error {
	if len(data) == 0 {
		data = json.RawMessage("{}")
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO events (task_id, kind, step, data, created_at)
		VALUES (NULLIF(?, ''), ?, ?, ?, ?)`, task.ID, kind, task.Step, data, timestamp())
	return err
}

func recordFields(ctx context.Context, tx *sql.Tx, task tasks.Task, kind tasks.EventKind, fields map[string]string) error {
	data, err := json.Marshal(fields)
	if err != nil {
		return err
	}
	return record(ctx, tx, task, kind, data)
}

// Events returns committed audit events in sequence order, optionally filtered by kind.
func (s *Store) Events(ctx context.Context, id string, kinds ...tasks.EventKind) ([]tasks.Event, error) {
	if _, err := s.Get(ctx, id); err != nil {
		return nil, err
	}
	query := `SELECT seq, kind, step, data, created_at FROM events WHERE task_id = ?`
	args := []any{id}
	if len(kinds) > 0 {
		query += " AND kind IN (?" + strings.Repeat(", ?", len(kinds)-1) + ")"
		for _, kind := range kinds {
			args = append(args, kind)
		}
	}
	rows, err := s.readDB.QueryContext(ctx, query+" ORDER BY seq", args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	events := []tasks.Event{}
	for rows.Next() {
		var event tasks.Event
		var createdAt int64
		if err := rows.Scan(&event.Seq, &event.Kind, &event.Step, &event.Data, &createdAt); err != nil {
			return nil, err
		}
		event.At = time.Unix(0, createdAt).UTC()
		events = append(events, event)
	}
	return events, rows.Err()
}

// SetClock sets the clock used to check approval deadlines.
func (s *Store) SetClock(now func() time.Time) {
	if now != nil {
		s.now = now
	}
}

// SetScopedCommitNotifier reports task IDs whose events were committed.
func (s *Store) SetScopedCommitNotifier(notify func([]string)) { s.scopedNotify.Store(&notify) }
