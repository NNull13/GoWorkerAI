package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"os"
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
	// 13: a task can say what must be true for its work to be accepted.
	"ALTER TABLE tasks ADD COLUMN acceptance TEXT NOT NULL DEFAULT '' CHECK (octet_length(acceptance) <= 8000)",
	// 14: a person can approve the start of the tasks that others create.
	`CREATE TABLE hub_state_new (
	id                 INTEGER PRIMARY KEY CHECK (id = 1),
	active_revision_id TEXT    REFERENCES revisions(id),
	paused             INTEGER NOT NULL DEFAULT 0 CHECK (paused IN (0, 1)),
	max_slots          INTEGER NOT NULL DEFAULT 1 CHECK (max_slots BETWEEN 1 AND 64),
	autonomy_paused    INTEGER NOT NULL DEFAULT 0 CHECK (autonomy_paused IN (0, 1)),
	autonomy_by        TEXT    NOT NULL DEFAULT '',
	autonomy_why       TEXT    NOT NULL DEFAULT '',
	updated_at         INTEGER NOT NULL,
	start_approval     INTEGER NOT NULL DEFAULT 0 CHECK (start_approval IN (0, 1))
) STRICT;
INSERT INTO hub_state_new (id, active_revision_id, paused, max_slots, autonomy_paused, autonomy_by, autonomy_why, updated_at)
	SELECT id, active_revision_id, paused, max_slots, autonomy_paused, autonomy_by, autonomy_why, updated_at FROM hub_state;
DROP TABLE hub_state;
ALTER TABLE hub_state_new RENAME TO hub_state;
CREATE TABLE tasks_new (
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
	acceptance       TEXT    NOT NULL DEFAULT '' CHECK (octet_length(acceptance) <= 8000),
	CHECK (status <> 'paused' OR reason IN ('provider_limit', 'retry_window', 'budget', 'login_required', 'config_changed', 'decision_needed', 'start_approval')),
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
INSERT INTO tasks_new (id, revision_id, workflow, project, inputs, request_key, signature, source, parent_task_id, parent_mailbox, status, step, reason, resume_at, provider_session, revise_session, delivered_branch, delivered_commit, created_at, finished_at, reconciled_at, handled_at, handled_note, base_task_id, acceptance)
	SELECT id, revision_id, workflow, project, inputs, request_key, signature, source, parent_task_id, parent_mailbox, status, step, reason, resume_at, provider_session, revise_session, delivered_branch, delivered_commit, created_at, finished_at, reconciled_at, handled_at, handled_note, base_task_id, acceptance FROM tasks;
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
	// 15: a task can wait for the answer to the question of an agent.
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
	acceptance       TEXT    NOT NULL DEFAULT '' CHECK (octet_length(acceptance) <= 8000),
	CHECK (status <> 'paused' OR reason IN ('provider_limit', 'retry_window', 'budget', 'login_required', 'config_changed', 'decision_needed', 'start_approval', 'answer_needed')),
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
INSERT INTO tasks_new (id, revision_id, workflow, project, inputs, request_key, signature, source, parent_task_id, parent_mailbox, status, step, reason, resume_at, provider_session, revise_session, delivered_branch, delivered_commit, created_at, finished_at, reconciled_at, handled_at, handled_note, base_task_id, acceptance)
	SELECT id, revision_id, workflow, project, inputs, request_key, signature, source, parent_task_id, parent_mailbox, status, step, reason, resume_at, provider_session, revise_session, delivered_branch, delivered_commit, created_at, finished_at, reconciled_at, handled_at, handled_note, base_task_id, acceptance FROM tasks;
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
	// 16: a step keeps the reasoning effort that its profile asked for.
	"ALTER TABLE step_usage ADD COLUMN effort TEXT NOT NULL DEFAULT ''",
}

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
	updated_at         INTEGER NOT NULL,
	start_approval     INTEGER NOT NULL DEFAULT 0 CHECK (start_approval IN (0, 1))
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
	acceptance       TEXT    NOT NULL DEFAULT '' CHECK (octet_length(acceptance) <= 8000),
	CHECK (status <> 'paused' OR reason IN ('provider_limit', 'retry_window', 'budget', 'login_required', 'config_changed', 'decision_needed', 'start_approval', 'answer_needed')),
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
	effort         TEXT    NOT NULL DEFAULT '',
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

// prepareSchema creates the schema of an empty database or upgrades the one at
// path with the migration steps.
func (s *Store) prepareSchema(ctx context.Context, path string, steps []string) error {
	var appID, version, tableCount int
	if err := s.db.QueryRowContext(ctx, "PRAGMA application_id").Scan(&appID); err != nil {
		return fmt.Errorf("read application_id: %w", err)
	}
	if err := s.db.QueryRowContext(ctx, "PRAGMA user_version").Scan(&version); err != nil {
		return fmt.Errorf("read user_version: %w", err)
	}
	if err := s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name NOT LIKE 'sqlite_%'").Scan(&tableCount); err != nil {
		return fmt.Errorf("inspect schema: %w", err)
	}

	switch {
	case tableCount == 0 && appID == 0 && version == 0:
		// auto_vacuum and journal_mode must be set before creating any table.
		if _, err := s.db.ExecContext(ctx, "PRAGMA auto_vacuum = INCREMENTAL"); err != nil {
			return fmt.Errorf("set auto_vacuum: %w", err)
		}
		if _, err := s.db.ExecContext(ctx, "PRAGMA journal_mode = WAL"); err != nil {
			return fmt.Errorf("set journal mode: %w", err)
		}
		if err := s.createSchema(ctx); err != nil {
			return fmt.Errorf("initialize run store: %w", err)
		}
		version = schemaVersion
	case appID != applicationID || version < baselineVersion:
		return errors.New(errUnsupportedSchema)
	case version > baselineVersion+len(steps):
		// A database from a newer build is never modified.
		message := fmt.Sprintf(errNewerSchema, version, baselineVersion+len(steps))
		copied := upgradeCopy(path, baselineVersion+len(steps))
		if _, err := os.Lstat(copied); err == nil {
			message += fmt.Sprintf(errBackupSchema, path, copied)
		}
		return errors.New(message)
	default:
		if _, err := s.db.ExecContext(ctx, "PRAGMA journal_mode = WAL"); err != nil {
			return fmt.Errorf("set journal mode: %w", err)
		}
	}
	return migrate(ctx, s.db, path, version, steps)
}

func (s *Store) createSchema(ctx context.Context) error {
	return s.write(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, schema); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "INSERT INTO hub_state (id, updated_at) VALUES (1, ?)", s.nowMillis()); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, fmt.Sprintf("PRAGMA application_id = %d", applicationID)); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, fmt.Sprintf("PRAGMA user_version = %d", schemaVersion))
		return err
	})
}

// upgradeCopy names the copy that an upgrade makes of a database of that version.
func upgradeCopy(path string, version int) string {
	return fmt.Sprintf("%s.v%d.bak", path, version)
}

// migrate applies the steps that take the database at path from version to
// baselineVersion+len(steps). It first copies the database to
// path.v<version>.bak; an interrupted upgrade resumes after the last committed
// step.
func migrate(ctx context.Context, db *sql.DB, path string, version int, steps []string) error {
	if version >= baselineVersion+len(steps) {
		return nil
	}
	if err := backup(ctx, db, upgradeCopy(path, version)); err != nil {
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
