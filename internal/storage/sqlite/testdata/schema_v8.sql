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
	CHECK (status <> 'paused' OR reason IN ('provider_limit', 'retry_window', 'budget', 'login_required', 'config_changed')),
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
