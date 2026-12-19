// Package runstore persists run state and its audit trail in SQLite.
package runstore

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
	"time"

	_ "modernc.org/sqlite"
)

var (
	ErrNotFound        = errors.New("not found")
	ErrConflict        = errors.New("state conflict")
	ErrPaused          = errors.New("hub is paused")
	ErrCancelRequested = errors.New("cancellation requested")
)

type Store struct {
	db *sql.DB
}

type Revision struct {
	ID   string `json:"id"`
	Data []byte `json:"data"`
}

type Request struct {
	Workflow  string          `json:"workflow"`
	Project   string          `json:"project"`
	Inputs    json.RawMessage `json:"inputs"`
	Key       string          `json:"key,omitempty"`
	Signature string          `json:"-"`
}

const (
	Queued           = "queued"
	Running          = "running"
	Cancelling       = "cancelling"
	AwaitingApproval = "awaiting_approval"
	Ready            = "ready"
	Succeeded        = "succeeded"
	Failed           = "failed"
	Cancelled        = "cancelled"
	Interrupted      = "interrupted"
)

type Task struct {
	ID           string          `json:"id"`
	Seq          int64           `json:"seq"`
	Revision     string          `json:"revision"`
	Workflow     string          `json:"workflow"`
	Project      string          `json:"project"`
	Inputs       json.RawMessage `json:"inputs"`
	Status       string          `json:"status"`
	Step         int             `json:"step"`
	AttemptID    string          `json:"attempt_id,omitempty"`
	Reason       string          `json:"reason,omitempty"`
	Deduplicated bool            `json:"deduplicated"`
}

type Approval struct {
	ID        string          `json:"id"`
	TaskID    string          `json:"task_id"`
	AttemptID string          `json:"attempt_id"`
	Step      int             `json:"step"`
	Hash      string          `json:"hash"`
	Subject   json.RawMessage `json:"subject"`
	State     string          `json:"state"`
	Expires   time.Time       `json:"expires"`
}

type Event struct {
	Seq  int64           `json:"seq"`
	Kind string          `json:"kind"`
	Step int             `json:"step"`
	Data json.RawMessage `json:"data"`
	At   time.Time       `json:"at"`
}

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

// Open initializes a run store. The caller owns the daemon lock for path.
func Open(path string) (*Store, error) {
	options := url.Values{
		"_pragma": {"busy_timeout(5000)", "foreign_keys(1)", "synchronous(FULL)"},
		"_txlock": {"immediate"},
	}
	dsn := "file::memory:?" + options.Encode()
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
	s := &Store{db: db}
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
			_, err := tx.ExecContext(ctx, "PRAGMA user_version = 1")
			return err
		case 1:
			return nil
		default:
			return fmt.Errorf("unsupported store schema version %d", version)
		}
	}); err != nil {
		db.Close()
		return nil, fmt.Errorf("initialize run store: %w", err)
	}
	return s, nil
}

func (s *Store) Close() error {
	return s.db.Close()
}

func (s *Store) write(ctx context.Context, update func(*sql.Tx) error) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := update(tx); err != nil {
		return err
	}
	return tx.Commit()
}

// Publish activates an immutable snapshot if the current revision matches expected.
// The value "none" requires that no revision is active.
func (s *Store) Publish(ctx context.Context, expected string, data []byte) (Revision, error) {
	digest := sha256.Sum256(data)
	revision := Revision{ID: hex.EncodeToString(digest[:]), Data: data}
	if expected == "none" {
		expected = ""
	}
	err := s.write(ctx, func(tx *sql.Tx) error {
		var active string
		if err := tx.QueryRowContext(ctx, "SELECT COALESCE(revision, '') FROM hub").Scan(&active); err != nil {
			return err
		}
		if active != expected {
			return fmt.Errorf("%w: expected revision %q, active revision %q", ErrConflict, expected, active)
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO revisions (id, data, created_at)
			VALUES (?, ?, ?) ON CONFLICT (id) DO NOTHING`, revision.ID, data, timestamp()); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, "UPDATE hub SET revision = ?", revision.ID)
		return err
	})
	if err != nil {
		return Revision{}, err
	}
	return revision, nil
}

func (s *Store) Active(ctx context.Context) (Revision, error) {
	return scanRevision(s.db.QueryRowContext(ctx, `SELECT revisions.id, revisions.data
		FROM hub JOIN revisions ON revisions.id = hub.revision`))
}

func (s *Store) Revision(ctx context.Context, id string) (Revision, error) {
	return scanRevision(s.db.QueryRowContext(ctx, "SELECT id, data FROM revisions WHERE id = ?", id))
}

func scanRevision(row *sql.Row) (Revision, error) {
	var revision Revision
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
		return ErrNotFound
	}
	return err
}

func timestamp() int64 {
	return time.Now().UnixNano()
}

func record(ctx context.Context, tx *sql.Tx, task Task, kind string, data json.RawMessage) error {
	if len(data) == 0 {
		data = json.RawMessage("{}")
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO events (task_id, kind, step, data, created_at)
		VALUES (?, ?, ?, ?, ?)`, task.ID, kind, task.Step, data, timestamp())
	return err
}

func recordFields(ctx context.Context, tx *sql.Tx, task Task, kind string, fields map[string]string) error {
	data, err := json.Marshal(fields)
	if err != nil {
		return err
	}
	return record(ctx, tx, task, kind, data)
}

func (s *Store) Events(ctx context.Context, id string) ([]Event, error) {
	if _, err := s.Get(ctx, id); err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT seq, kind, step, data, created_at
		FROM events WHERE task_id = ? ORDER BY seq`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	events := []Event{}
	for rows.Next() {
		var event Event
		var createdAt int64
		if err := rows.Scan(&event.Seq, &event.Kind, &event.Step, &event.Data, &createdAt); err != nil {
			return nil, err
		}
		event.At = time.Unix(0, createdAt).UTC()
		events = append(events, event)
	}
	return events, rows.Err()
}
