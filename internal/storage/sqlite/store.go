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
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	_ "modernc.org/sqlite"

	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
)

const (
	applicationID = 1196900681 // 'GWAI' (0x47574149)
	schemaVersion = 12
	// baselineVersion is the oldest schema that migrations upgrade. Older
	// databases come from development builds and are refused.
	baselineVersion = 8

	taskPrefix     = "t"
	approvalPrefix = "ap"
	attemptPrefix  = "at"

	maxRevisionBytes   = 2 << 20   // 2 MiB
	maxInputsBytes     = 128 << 10 // 128 KiB
	maxRequestKeyBytes = 128
	maxEvidenceBytes   = 64 << 10  // 64 KiB
	maxSubjectBytes    = 256 << 10 // 256 KiB
	maxFeedbackBytes   = 8 << 10   // 8 KiB
	maxEventDataBytes  = 64 << 10  // 64 KiB

	errUnsupportedSchema = "state store schema is not supported: move the state directory aside and start again"
	errNewerSchema       = "state store schema version %d is newer than this build supports (%d): use a newer goworker"
)

// migrations[i] is the SQL that takes the schema from version baselineVersion+i
// to the next one; schemaVersion must equal baselineVersion+len(migrations), and
// the CREATE statements in schema must match the migrated result.
//
// Each step runs in its own transaction with foreign keys off, so it can change a
// CHECK constraint by rebuilding the table as SQLite documents
// (https://sqlite.org/lang_altertable.html#otheralter): CREATE TABLE x_new with
// the new definition, INSERT INTO x_new SELECT ... FROM x, DROP TABLE x, ALTER
// TABLE x_new RENAME TO x, then recreate the indexes and triggers of x. With
// foreign keys off, DROP TABLE does not cascade to child rows and references to x
// from other tables stay valid. PRAGMA foreign_key_check must pass before a step
// commits.
var migrations = []string{
	// 9: a task page finds newer tasks of the same workflow and project.
	"CREATE INDEX tasks_workflow_project ON tasks (workflow, project, id)",
	// 10: scoped operator tokens, and one shape for the actor of an event.
	`CREATE TABLE tokens (
	name       TEXT    PRIMARY KEY CHECK (name <> ''),
	hash       TEXT    NOT NULL UNIQUE CHECK (length(hash) = 64),
	scope      TEXT    NOT NULL CHECK (scope <> ''),
	created_at INTEGER NOT NULL,
	expires_at INTEGER NOT NULL,
	revoked_at INTEGER
) STRICT;
UPDATE events SET data = json_set(data, '$.actor', json_object('kind', json_extract(data, '$.actor')))
	WHERE kind IN ('approval_forced', 'delivery_started', 'delivered', 'delivery_failed') AND json_type(data, '$.actor') = 'text';`,
	// 11: a task can start from the work of another one.
	"ALTER TABLE tasks ADD COLUMN base_task_id INTEGER REFERENCES tasks(id)",
	// 12: a task can wait for a person to choose the path of a decision.
	`CREATE TABLE tasks_new (
	id               INTEGER PRIMARY KEY AUTOINCREMENT,
	revision_id      TEXT    NOT NULL REFERENCES revisions(id),
	workflow         TEXT    NOT NULL CHECK (workflow <> ''),
	project          TEXT    NOT NULL CHECK (project <> ''),
	inputs           TEXT    NOT NULL CHECK (json_valid(inputs) AND json_type(inputs) = 'object' AND octet_length(inputs) <= 131072),
	request_key      TEXT    UNIQUE CHECK (request_key IS NULL OR (request_key <> '' AND octet_length(request_key) <= 128)),
	signature        TEXT    NOT NULL CHECK (length(signature) = 64),
	source           TEXT    NOT NULL DEFAULT 'operator' CHECK (source <> ''),
	parent_task_id   INTEGER REFERENCES tasks(id),
	parent_mailbox   INTEGER NOT NULL DEFAULT 0 CHECK (parent_mailbox IN (0, 1) AND (parent_mailbox = 0 OR parent_task_id IS NOT NULL)),
	status           TEXT    NOT NULL DEFAULT 'queued' CHECK (status IN ('queued', 'running', 'cancelling', 'awaiting_approval', 'ready', 'paused', 'waiting', 'succeeded', 'failed', 'cancelled', 'interrupted', 'rejected')),
	step             INTEGER NOT NULL DEFAULT 0 CHECK (step >= 0),
	reason           TEXT    NOT NULL DEFAULT '',
	resume_at        INTEGER,
	provider_session TEXT,
	revise_session   TEXT,
	delivered_branch TEXT,
	delivered_commit TEXT,
	created_at       INTEGER NOT NULL,
	finished_at      INTEGER,
	reconciled_at    INTEGER,
	handled_at       INTEGER,
	handled_note     TEXT    CHECK (handled_note IS NULL OR (handled_note <> '' AND octet_length(handled_note) <= 500)),
	base_task_id     INTEGER REFERENCES tasks(id),
	CHECK (status <> 'paused' OR reason IN ('provider_limit', 'retry_window', 'budget', 'login_required', 'config_changed', 'decision_needed')),
	-- Only a provider limit, a retry window or a spent budget resumes on a timer.
	CHECK ((resume_at IS NOT NULL) = (status = 'paused' AND reason IN ('provider_limit', 'retry_window', 'budget'))),
	CHECK (provider_session IS NULL OR status IN ('paused', 'queued', 'ready', 'awaiting_approval', 'running', 'cancelling')),
	CHECK (revise_session IS NULL OR status IN ('paused', 'waiting', 'queued', 'ready', 'awaiting_approval', 'running', 'cancelling')),
	CHECK ((delivered_branch IS NULL) = (delivered_commit IS NULL)),
	CHECK (delivered_branch IS NULL OR status IN ('succeeded', 'interrupted')),
	CHECK ((finished_at IS NOT NULL) = (status IN ('succeeded', 'failed', 'cancelled', 'interrupted', 'rejected'))),
	CHECK (reconciled_at IS NULL OR status = 'interrupted'),
	CHECK ((handled_at IS NULL) = (handled_note IS NULL)),
	CHECK (handled_at IS NULL OR status IN ('failed', 'cancelled', 'interrupted'))
) STRICT;
INSERT INTO tasks_new (id, revision_id, workflow, project, inputs, request_key, signature, source, parent_task_id, parent_mailbox, status, step, reason, resume_at, provider_session, revise_session, delivered_branch, delivered_commit, created_at, finished_at, reconciled_at, handled_at, handled_note, base_task_id)
	SELECT id, revision_id, workflow, project, inputs, request_key, signature, source, parent_task_id, parent_mailbox, status, step, reason, resume_at, provider_session, revise_session, delivered_branch, delivered_commit, created_at, finished_at, reconciled_at, handled_at, handled_note, base_task_id FROM tasks;
-- An ID is never used again, also after the task with the highest one is gone.
DELETE FROM sqlite_sequence WHERE name = 'tasks_new';
INSERT INTO sqlite_sequence (name, seq) SELECT 'tasks_new', seq FROM sqlite_sequence WHERE name = 'tasks';
DROP TABLE tasks;
ALTER TABLE tasks_new RENAME TO tasks;
CREATE INDEX tasks_open_by_project ON tasks (project)
	WHERE status IN ('running', 'cancelling', 'awaiting_approval', 'ready', 'paused');
CREATE INDEX tasks_waiting      ON tasks (id) WHERE status = 'waiting';
CREATE INDEX tasks_dispatch     ON tasks (status, id);
CREATE INDEX tasks_due_paused   ON tasks (resume_at, id) WHERE status = 'paused' AND resume_at IS NOT NULL;
CREATE INDEX tasks_unreconciled ON tasks (id) WHERE status = 'interrupted' AND reconciled_at IS NULL;
CREATE INDEX tasks_trigger_source ON tasks (source, created_at);
CREATE INDEX tasks_parent       ON tasks (parent_task_id, id) WHERE parent_task_id IS NOT NULL;
CREATE INDEX tasks_workflow_project ON tasks (workflow, project, id);`,
}

// Store implements storage.Store on top of SQLite.
type Store struct {
	db           *sql.DB
	readDB       *sql.DB
	now          func() time.Time
	notify       atomic.Pointer[func()]
	scopedNotify atomic.Pointer[func([]string)]
	// temp is the file backing a ":memory:" store, removed on Close.
	temp string
}

var _ storage.Store = (*Store)(nil)

const schema = `
CREATE TABLE revisions (
	id         TEXT    PRIMARY KEY CHECK (length(id) = 64),
	data       TEXT    NOT NULL CHECK (json_valid(data) AND octet_length(data) <= 2097152),
	created_at INTEGER NOT NULL
) STRICT;

CREATE TABLE hub_state (
	id                 INTEGER PRIMARY KEY CHECK (id = 1),
	active_revision_id TEXT    REFERENCES revisions(id),
	paused             INTEGER NOT NULL DEFAULT 0 CHECK (paused IN (0, 1)),
	max_slots          INTEGER NOT NULL DEFAULT 1 CHECK (max_slots BETWEEN 1 AND 64),
	autonomy_paused    INTEGER NOT NULL DEFAULT 0 CHECK (autonomy_paused IN (0, 1)),
	autonomy_by        TEXT    NOT NULL DEFAULT '',
	autonomy_why       TEXT    NOT NULL DEFAULT '',
	updated_at         INTEGER NOT NULL
) STRICT;

-- Scoped operator tokens. The secret itself is only in the token's file.
CREATE TABLE tokens (
	name       TEXT    PRIMARY KEY CHECK (name <> ''),
	hash       TEXT    NOT NULL UNIQUE CHECK (length(hash) = 64),
	scope      TEXT    NOT NULL CHECK (scope <> ''),
	created_at INTEGER NOT NULL,
	expires_at INTEGER NOT NULL,
	revoked_at INTEGER
) STRICT;

CREATE TABLE trigger_state (
 id             TEXT PRIMARY KEY,
 source_key     TEXT NOT NULL,
 cursor         TEXT NOT NULL,
 pending        TEXT NOT NULL DEFAULT '',
 deferred       TEXT NOT NULL DEFAULT '',
 next_poll_at   INTEGER,
 last_polled_at INTEGER,
 last_error     TEXT NOT NULL DEFAULT '',
 paused         INTEGER NOT NULL DEFAULT 0 CHECK (paused IN (0, 1)),
 failures       INTEGER NOT NULL DEFAULT 0 CHECK (failures >= 0)
) STRICT;

CREATE TABLE tasks (
	id               INTEGER PRIMARY KEY AUTOINCREMENT,
	revision_id      TEXT    NOT NULL REFERENCES revisions(id),
	workflow         TEXT    NOT NULL CHECK (workflow <> ''),
	project          TEXT    NOT NULL CHECK (project <> ''),
	inputs           TEXT    NOT NULL CHECK (json_valid(inputs) AND json_type(inputs) = 'object' AND octet_length(inputs) <= 131072),
	request_key      TEXT    UNIQUE CHECK (request_key IS NULL OR (request_key <> '' AND octet_length(request_key) <= 128)),
	signature        TEXT    NOT NULL CHECK (length(signature) = 64),
	source           TEXT    NOT NULL DEFAULT 'operator' CHECK (source <> ''),
	parent_task_id   INTEGER REFERENCES tasks(id),
	parent_mailbox   INTEGER NOT NULL DEFAULT 0 CHECK (parent_mailbox IN (0, 1) AND (parent_mailbox = 0 OR parent_task_id IS NOT NULL)),
	status           TEXT    NOT NULL DEFAULT 'queued' CHECK (status IN ('queued', 'running', 'cancelling', 'awaiting_approval', 'ready', 'paused', 'waiting', 'succeeded', 'failed', 'cancelled', 'interrupted', 'rejected')),
	step             INTEGER NOT NULL DEFAULT 0 CHECK (step >= 0),
	reason           TEXT    NOT NULL DEFAULT '',
	resume_at        INTEGER,
	provider_session TEXT,
	revise_session   TEXT,
	delivered_branch TEXT,
	delivered_commit TEXT,
	created_at       INTEGER NOT NULL,
	finished_at      INTEGER,
	reconciled_at    INTEGER,
	handled_at       INTEGER,
	handled_note     TEXT    CHECK (handled_note IS NULL OR (handled_note <> '' AND octet_length(handled_note) <= 500)),
	base_task_id     INTEGER REFERENCES tasks(id),
	CHECK (status <> 'paused' OR reason IN ('provider_limit', 'retry_window', 'budget', 'login_required', 'config_changed', 'decision_needed')),
	-- Only a provider limit, a retry window or a spent budget resumes on a timer.
	CHECK ((resume_at IS NOT NULL) = (status = 'paused' AND reason IN ('provider_limit', 'retry_window', 'budget'))),
	CHECK (provider_session IS NULL OR status IN ('paused', 'queued', 'ready', 'awaiting_approval', 'running', 'cancelling')),
	CHECK (revise_session IS NULL OR status IN ('paused', 'waiting', 'queued', 'ready', 'awaiting_approval', 'running', 'cancelling')),
	CHECK ((delivered_branch IS NULL) = (delivered_commit IS NULL)),
	CHECK (delivered_branch IS NULL OR status IN ('succeeded', 'interrupted')),
	CHECK ((finished_at IS NOT NULL) = (status IN ('succeeded', 'failed', 'cancelled', 'interrupted', 'rejected'))),
	CHECK (reconciled_at IS NULL OR status = 'interrupted'),
	CHECK ((handled_at IS NULL) = (handled_note IS NULL)),
	CHECK (handled_at IS NULL OR status IN ('failed', 'cancelled', 'interrupted'))
) STRICT;
CREATE TABLE project_dispatch_limits (
 project TEXT PRIMARY KEY CHECK (project <> ''),
 max_parallel INTEGER NOT NULL CHECK (max_parallel BETWEEN 1 AND 64)
) STRICT;
-- A waiting coordinator holds no project reservation, so its children can run.
CREATE INDEX tasks_open_by_project ON tasks (project)
	WHERE status IN ('running', 'cancelling', 'awaiting_approval', 'ready', 'paused');
CREATE INDEX tasks_waiting      ON tasks (id) WHERE status = 'waiting';
CREATE INDEX tasks_dispatch     ON tasks (status, id);
CREATE INDEX tasks_due_paused   ON tasks (resume_at, id) WHERE status = 'paused' AND resume_at IS NOT NULL;
CREATE INDEX tasks_unreconciled ON tasks (id) WHERE status = 'interrupted' AND reconciled_at IS NULL;
CREATE INDEX tasks_trigger_source ON tasks (source, created_at);
CREATE INDEX tasks_parent       ON tasks (parent_task_id, id) WHERE parent_task_id IS NOT NULL;
CREATE INDEX tasks_workflow_project ON tasks (workflow, project, id);

CREATE TABLE attempts (
	id         INTEGER PRIMARY KEY AUTOINCREMENT,
	task_id    INTEGER NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
	attempt_no INTEGER NOT NULL CHECK (attempt_no >= 1),
	first_step INTEGER NOT NULL CHECK (first_step >= 0),
	opened_at  INTEGER NOT NULL,
	closed_at  INTEGER,
	outcome    TEXT    CHECK (outcome IS NULL OR outcome IN ('awaiting_approval', 'paused', 'waiting', 'succeeded', 'failed', 'cancelled', 'interrupted')),
	UNIQUE (task_id, attempt_no),
	CHECK ((closed_at IS NULL) = (outcome IS NULL))
) STRICT;
CREATE UNIQUE INDEX one_open_attempt ON attempts (task_id) WHERE closed_at IS NULL;

-- Execution leases: a running attempt holds one slot in 1..hub_state.max_slots.
CREATE TABLE slots (
	slot_id    INTEGER PRIMARY KEY CHECK (slot_id BETWEEN 1 AND 64),
	attempt_id INTEGER NOT NULL UNIQUE REFERENCES attempts(id) ON DELETE CASCADE,
	task_id    INTEGER NOT NULL UNIQUE REFERENCES tasks(id) ON DELETE CASCADE,
	claimed_at INTEGER NOT NULL
) STRICT;

CREATE TABLE step_usage (
	attempt_id     INTEGER NOT NULL REFERENCES attempts(id) ON DELETE CASCADE,
	seq            INTEGER NOT NULL CHECK (seq >= 1),
	task_id        INTEGER NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
	step           INTEGER NOT NULL CHECK (step >= 0),
	step_id        TEXT    NOT NULL CHECK (step_id <> ''),
	member         TEXT    NOT NULL DEFAULT '',
	profile        TEXT    NOT NULL CHECK (profile <> ''),
	provider       TEXT    NOT NULL CHECK (provider <> ''),
	model          TEXT    NOT NULL DEFAULT '',
	started_at     INTEGER NOT NULL,
	duration_ms    INTEGER NOT NULL CHECK (duration_ms >= 0),
	tokens_in      INTEGER CHECK (tokens_in >= 0),
	tokens_out     INTEGER CHECK (tokens_out >= 0),
	cached         INTEGER CHECK (cached >= 0),
	reasoning      INTEGER CHECK (reasoning >= 0),
	cost_micro_usd INTEGER CHECK (cost_micro_usd >= 0),
	PRIMARY KEY (attempt_id, seq)
) STRICT;
CREATE INDEX attempts_first ON attempts (opened_at) WHERE attempt_no = 1;
CREATE INDEX step_usage_started ON step_usage (started_at);
CREATE INDEX step_usage_provider_started ON step_usage (provider, started_at);
CREATE INDEX step_usage_task    ON step_usage (task_id);

CREATE TABLE approvals (
	id            INTEGER PRIMARY KEY AUTOINCREMENT,
	task_id       INTEGER NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
	attempt_id    INTEGER NOT NULL REFERENCES attempts(id) ON DELETE CASCADE,
	step          INTEGER NOT NULL CHECK (step >= 0),
	subject_hash  TEXT    NOT NULL CHECK (length(subject_hash) = 64),
	subject       TEXT    NOT NULL CHECK (json_valid(subject) AND octet_length(subject) <= 262144),
	state         TEXT    NOT NULL DEFAULT 'pending' CHECK (state IN ('pending', 'approved', 'rejected', 'expired', 'cancelled', 'superseded', 'changes_requested')),
	reason        TEXT,
	feedback      TEXT    CHECK (feedback IS NULL OR octet_length(feedback) <= 8192),
	max_revisions INTEGER NOT NULL DEFAULT 2 CHECK (max_revisions BETWEEN 0 AND 5),
	created_at    INTEGER NOT NULL,
	expires_at    INTEGER NOT NULL,
	decided_at    INTEGER,
	CHECK ((feedback IS NOT NULL) = (state = 'changes_requested')),
	CHECK ((decided_at IS NULL) = (state = 'pending'))
) STRICT;
CREATE UNIQUE INDEX one_pending_approval ON approvals (task_id) WHERE state = 'pending';
CREATE INDEX approvals_gate     ON approvals (task_id, step, id);
CREATE INDEX approvals_attempt  ON approvals (attempt_id);
CREATE INDEX approvals_pending  ON approvals (id) WHERE state = 'pending';
CREATE INDEX approvals_expiry   ON approvals (expires_at) WHERE state = 'pending';

CREATE TABLE events (
	seq        INTEGER PRIMARY KEY AUTOINCREMENT,
	task_id    INTEGER REFERENCES tasks(id) ON DELETE CASCADE,
	attempt_id INTEGER REFERENCES attempts(id) ON DELETE CASCADE,
	step       INTEGER NOT NULL DEFAULT 0 CHECK (step >= 0),
	kind       TEXT    NOT NULL CHECK (kind <> ''),
	ephemeral  INTEGER NOT NULL DEFAULT 0 CHECK (ephemeral IN (0, 1)),
	data       TEXT    NOT NULL CHECK (json_valid(data) AND octet_length(data) <= 65536),
	created_at INTEGER NOT NULL,
	CHECK (ephemeral = 0 OR attempt_id IS NOT NULL),
	CHECK (task_id IS NOT NULL OR attempt_id IS NULL)
) STRICT;
CREATE INDEX events_trigger ON events (json_extract(data, '$.trigger_id'), seq)
	WHERE task_id IS NULL AND kind IN ('trigger_fired', 'trigger_skipped', 'trigger_admitted', 'trigger_error',
		'trigger_paused', 'trigger_resumed', 'rail_blocked_admission');
CREATE INDEX events_task       ON events (task_id, seq);
CREATE INDEX events_attempt    ON events (attempt_id, seq);
CREATE INDEX events_milestones ON events (task_id, seq) WHERE ephemeral = 0;
`

func formatID(prefix string, n int64) string {
	return fmt.Sprintf("%s_%04d", prefix, n)
}

func parseID(prefix, s string) (int64, error) {
	full := prefix + "_"
	if !strings.HasPrefix(s, full) {
		return 0, fmt.Errorf("%w: invalid %s id %q", storage.ErrNotFound, prefix, s)
	}
	digits := s[len(full):]
	if digits == "" {
		return 0, fmt.Errorf("%w: invalid %s id %q", storage.ErrNotFound, prefix, s)
	}
	for i := range len(digits) {
		if digits[i] < '0' || digits[i] > '9' {
			return 0, fmt.Errorf("%w: invalid %s id %q", storage.ErrNotFound, prefix, s)
		}
	}
	n, err := strconv.ParseInt(digits, 10, 64)
	if err != nil || n <= 0 {
		return 0, fmt.Errorf("%w: invalid %s id %q", storage.ErrNotFound, prefix, s)
	}
	return n, nil
}

func isEphemeral(kind tasks.EventKind) int {
	switch kind {
	case tasks.AgentMessage, tasks.AgentToolCall, tasks.AgentToolResult, tasks.AgentFileChange, tasks.AgentUsage:
		return 1
	default:
		return 0
	}
}

func commonPragmas() []string {
	return []string{
		"busy_timeout(5000)",
		"foreign_keys(1)",
		"synchronous(NORMAL)",
		"temp_store(MEMORY)",
		"secure_delete(FAST)",
		"journal_size_limit(67108864)",
	}
}

// Open initializes a SQLite run store, upgrading an older schema in place. The
// caller owns the daemon lock for path.
func Open(path string, clocks ...func() time.Time) (*Store, error) {
	return open(path, migrations, clocks...)
}

// open is Open with the migration steps as a parameter.
func open(path string, steps []string, clocks ...func() time.Time) (*Store, error) {
	options := url.Values{
		"_pragma": commonPragmas(),
		"_txlock": {"immediate"},
	}
	var temp string
	if path == ":memory:" {
		// A private file keeps the WAL locking of a real store: a shared-cache memory
		// database takes table locks that can deadlock its read and write connections.
		f, err := os.CreateTemp("", "goworker-store-*.sqlite")
		if err != nil {
			return nil, fmt.Errorf("create temporary store: %w", err)
		}
		if err := f.Close(); err != nil {
			return nil, err
		}
		path, temp = f.Name(), f.Name()
	}
	absolute, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	f, err := os.OpenFile(absolute, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open store file: %w", err)
	}
	if err := f.Close(); err != nil {
		return nil, err
	}
	dsn := (&url.URL{Scheme: "file", Path: absolute, RawQuery: options.Encode()}).String()
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	s := &Store{db: db, now: time.Now, temp: temp}
	if len(clocks) > 0 && clocks[0] != nil {
		s.now = clocks[0]
	}
	ctx := context.Background()

	var appID, version, tableCount int
	if err := db.QueryRowContext(ctx, "PRAGMA application_id").Scan(&appID); err != nil {
		db.Close()
		return nil, fmt.Errorf("read application_id: %w", err)
	}
	if err := db.QueryRowContext(ctx, "PRAGMA user_version").Scan(&version); err != nil {
		db.Close()
		return nil, fmt.Errorf("read user_version: %w", err)
	}
	if err := db.QueryRowContext(ctx, "SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name NOT LIKE 'sqlite_%'").Scan(&tableCount); err != nil {
		db.Close()
		return nil, fmt.Errorf("inspect schema: %w", err)
	}

	switch {
	case tableCount == 0 && appID == 0 && version == 0:
		// auto_vacuum and journal_mode must be set before creating any table.
		if _, err := db.ExecContext(ctx, "PRAGMA auto_vacuum = INCREMENTAL"); err != nil {
			db.Close()
			return nil, fmt.Errorf("set auto_vacuum: %w", err)
		}
		if _, err := db.ExecContext(ctx, "PRAGMA journal_mode = WAL"); err != nil {
			db.Close()
			return nil, fmt.Errorf("set journal mode: %w", err)
		}
		if err := s.write(ctx, func(tx *sql.Tx) error {
			if _, err := tx.ExecContext(ctx, schema); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, "INSERT INTO hub_state (id, updated_at) VALUES (1, ?)", s.nowMillis()); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, fmt.Sprintf("PRAGMA application_id = %d", applicationID)); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, fmt.Sprintf("PRAGMA user_version = %d", schemaVersion)); err != nil {
				return err
			}
			return nil
		}); err != nil {
			db.Close()
			return nil, fmt.Errorf("initialize run store: %w", err)
		}
		version = schemaVersion
	case appID != applicationID || version < baselineVersion:
		db.Close()
		return nil, errors.New(errUnsupportedSchema)
	case version > baselineVersion+len(steps):
		// A database from a newer build is never modified.
		db.Close()
		return nil, fmt.Errorf(errNewerSchema, version, baselineVersion+len(steps))
	default:
		if _, err := db.ExecContext(ctx, "PRAGMA journal_mode = WAL"); err != nil {
			db.Close()
			return nil, fmt.Errorf("set journal mode: %w", err)
		}
	}
	if err = migrate(ctx, db, absolute, version, steps); err != nil {
		db.Close()
		return nil, err
	}

	readPragmas := append(commonPragmas(), "query_only(1)")
	readOptions := url.Values{"_pragma": readPragmas}
	readDSN := (&url.URL{Scheme: "file", Path: absolute, RawQuery: readOptions.Encode()}).String()
	s.readDB, err = sql.Open("sqlite", readDSN)
	if err != nil {
		db.Close()
		return nil, err
	}
	s.readDB.SetMaxOpenConns(4)
	return s, nil
}

// migrate applies the steps that take the database at path from version to
// baselineVersion+len(steps). It first copies the database to
// path.v<version>.bak; an interrupted upgrade resumes after the last committed
// step.
func migrate(ctx context.Context, db *sql.DB, path string, version int, steps []string) error {
	if version >= baselineVersion+len(steps) {
		return nil
	}
	if err := backup(ctx, db, fmt.Sprintf("%s.v%d.bak", path, version)); err != nil {
		return fmt.Errorf("back up state store: %w", err)
	}
	// foreign_keys cannot change inside a transaction, so the steps share one
	// connection with it off. On error Open closes the database, so the
	// connection is never used again with foreign keys off.
	conn, err := db.Conn(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()
	if _, err = conn.ExecContext(ctx, "PRAGMA foreign_keys = OFF"); err != nil {
		return fmt.Errorf("disable foreign keys: %w", err)
	}
	for from := version; from < baselineVersion+len(steps); from++ {
		if err = applyStep(ctx, conn, steps[from-baselineVersion], from+1); err != nil {
			return fmt.Errorf("upgrade state store from version %d: %w", from, err)
		}
	}
	if _, err = conn.ExecContext(ctx, "PRAGMA foreign_keys = ON"); err != nil {
		return fmt.Errorf("enable foreign keys: %w", err)
	}
	return nil
}

// applyStep runs step and sets user_version to version in one transaction.
func applyStep(ctx context.Context, conn *sql.Conn, step string, version int) error {
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, step); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, fmt.Sprintf("PRAGMA user_version = %d", version)); err != nil {
		return err
	}
	var table string
	err = tx.QueryRowContext(ctx, `SELECT "table" FROM pragma_foreign_key_check LIMIT 1`).Scan(&table)
	if err == nil {
		return fmt.Errorf("foreign key violation in table %s", table)
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("check foreign keys: %w", err)
	}
	return tx.Commit()
}

// backup copies the database to backupPath with mode 0600 unless that file
// already exists. The copy is written under a temporary name first, so a
// partial copy never takes the backup's name.
func backup(ctx context.Context, db *sql.DB, backupPath string) error {
	_, err := os.Lstat(backupPath)
	if err == nil {
		// Keep the existing backup.
		return nil
	}
	if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	partial := backupPath + ".partial"
	if err = os.Remove(partial); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	// VACUUM INTO writes into an existing empty file, which keeps its mode.
	f, err := os.OpenFile(partial, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if closeErr := f.Close(); closeErr != nil {
		return closeErr
	}
	if _, err = db.ExecContext(ctx, "VACUUM INTO ?", partial); err != nil {
		return errors.Join(err, os.Remove(partial))
	}
	if err = os.Rename(partial, backupPath); err != nil {
		return errors.Join(err, os.Remove(partial))
	}
	return nil
}

// Close closes the underlying SQLite database handle.
func (s *Store) Close() error {
	err := errors.Join(s.readDB.Close(), s.db.Close())
	if s.temp != "" {
		for _, suffix := range []string{"", "-wal", "-shm"} {
			_ = os.Remove(s.temp + suffix)
		}
	}
	return err
}

// SetCommitNotifier installs a callback invoked after each successful write transaction.
func (s *Store) SetCommitNotifier(notify func()) {
	s.notify.Store(&notify)
}

func (s *Store) nowMillis() int64 {
	return s.now().UTC().UnixMilli()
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
		rows, err := tx.QueryContext(ctx, "SELECT DISTINCT task_id FROM events WHERE seq > ?", before)
		if err != nil {
			return err
		}
		for rows.Next() {
			var id sql.NullInt64
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return err
			}
			if id.Valid {
				taskIDs = append(taskIDs, formatID(taskPrefix, id.Int64))
			} else {
				taskIDs = append(taskIDs, "")
			}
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

// Publish activates an immutable snapshot and its dispatch limits if the current revision matches expected.
// The value "none" requires that no revision is active.
func (s *Store) Publish(ctx context.Context, expected string, data []byte, limits storage.DispatchLimits) (tasks.Revision, error) {
	if len(data) > maxRevisionBytes {
		return tasks.Revision{}, errors.New("revision data exceeds 2 MiB")
	}
	if !json.Valid(data) {
		return tasks.Revision{}, errors.New("revision data must be valid JSON")
	}
	digest := sha256.Sum256(data)
	revision := tasks.Revision{ID: hex.EncodeToString(digest[:]), Data: data}
	if expected == "none" {
		expected = ""
	}
	err := s.write(ctx, func(tx *sql.Tx) error {
		var active string
		if err := tx.QueryRowContext(ctx, "SELECT COALESCE(active_revision_id, '') FROM hub_state").Scan(&active); err != nil {
			return err
		}
		if active != expected {
			return fmt.Errorf("%w: expected revision %q, active revision %q", storage.ErrConflict, expected, active)
		}
		if err := replaceDispatchLimits(ctx, tx, limits); err != nil {
			return err
		}
		now := s.nowMillis()
		if err := syncTriggers(ctx, tx, limits.Triggers, now); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO revisions (id, data, created_at)
			VALUES (?, ?, ?) ON CONFLICT (id) DO NOTHING`, revision.ID, string(data), now); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "UPDATE hub_state SET active_revision_id = ?, max_slots = ?, updated_at = ?", revision.ID, limits.MaxSlots, now); err != nil {
			return err
		}
		return recordFields(ctx, tx, 0, 0, 0, tasks.ConfigPublished, map[string]string{"revision": revision.ID}, now)
	})
	if err != nil {
		return tasks.Revision{}, err
	}
	return revision, nil
}

func replaceDispatchLimits(ctx context.Context, tx *sql.Tx, limits storage.DispatchLimits) error {
	var highestSlot int
	if err := tx.QueryRowContext(ctx, "SELECT COALESCE(MAX(slot_id), 0) FROM slots").Scan(&highestSlot); err != nil {
		return err
	}
	if limits.MaxSlots < highestSlot {
		return fmt.Errorf("%w: max_slots %d is below leased slot %d", storage.ErrConflict, limits.MaxSlots, highestSlot)
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM project_dispatch_limits"); err != nil {
		return err
	}
	for project, limit := range limits.MaxParallel {
		if _, err := tx.ExecContext(ctx, "INSERT INTO project_dispatch_limits (project, max_parallel) VALUES (?, ?)", project, limit); err != nil {
			return err
		}
	}

	// Check all reservations, including projects removed from the manifest.
	var project string
	var limit, reservations int
	err := tx.QueryRowContext(ctx, `SELECT t.project, COALESCE(p.max_parallel, 1), COUNT(*)
		FROM tasks t LEFT JOIN project_dispatch_limits p ON p.project = t.project
		WHERE `+holdsProject+`
		GROUP BY t.project, p.max_parallel
		HAVING COUNT(*) > COALESCE(p.max_parallel, 1)
		ORDER BY t.project LIMIT 1`).Scan(&project, &limit, &reservations)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	return fmt.Errorf("%w: projects.%s.max_parallel %d is below %d reservations", storage.ErrConflict, project, limit, reservations)
}

// Active returns the currently active configuration revision.
func (s *Store) Active(ctx context.Context) (tasks.Revision, error) {
	return scanRevision(s.readDB.QueryRowContext(ctx, `SELECT revisions.id, revisions.data
		FROM hub_state JOIN revisions ON revisions.id = hub_state.active_revision_id`))
}

// Revision returns a stored immutable configuration revision by ID.
func (s *Store) Revision(ctx context.Context, id string) (tasks.Revision, error) {
	return scanRevision(s.readDB.QueryRowContext(ctx, "SELECT id, data FROM revisions WHERE id = ?", id))
}

func scanRevision(row *sql.Row) (tasks.Revision, error) {
	var revision tasks.Revision
	var data string
	err := row.Scan(&revision.ID, &data)
	revision.Data = []byte(data)
	return revision, findError(err)
}

type taskQueryer interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

// queryer is satisfied by both a database handle and a transaction.
type queryer interface {
	taskQueryer
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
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

// SetClock sets the clock used to check approval deadlines.
func (s *Store) SetClock(now func() time.Time) {
	if now != nil {
		s.now = now
	}
}

// SetScopedCommitNotifier reports task IDs whose events were committed.
func (s *Store) SetScopedCommitNotifier(notify func([]string)) { s.scopedNotify.Store(&notify) }
