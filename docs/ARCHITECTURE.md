# Architecture

This document describes the MVP design of GoWorkerAI v2 and the invariants it must keep. Items marked **Vision** are not built and are not part of the MVP. See ROADMAP for sequencing.

## Components (MVP)

| Package | Responsibility |
| --- | --- |
| `cmd/goworker` | CLI parsing, signals, exit codes. Sends mutating requests to the daemon. |
| `internal/daemon` | Owns the state directory lock, the local socket, the single scheduler, and shutdown. |
| `internal/store` | SQLite access, migrations, FIFO queue by `seq`, revisions, approvals, audit log. |
| `internal/task` | Pure task and approval state types and transition rules. No I/O. |
| `internal/config` | Strict typed loader for YAML and JSON, normalization, digest, validation. Starts no services. |
| `internal/runner` | One `Run` entry point with `fake`, `command`, and `codex` adapters. Owns argv execution, the environment allowlist, process groups, bounded output and logs, timeouts, and SIGTERM then SIGKILL. Returns `ErrUncertain` when it cannot verify that the process group stopped. |
| `internal/workspace` | Per-task workspace, validation command, cleanup, quarantine. |

The MVP list in the design notes did not include `internal/config`. It is added here because the configuration contract needs a typed loader that does not start services.

## Ownership and concurrency

- **One daemon per state directory.** The daemon takes an exclusive `flock` on the state directory and holds it for its lifetime.
- **Single owner of transitions.** One scheduler goroutine decides every task transition. Other goroutines (socket handlers, process readers) send requests or events to it and do not change task state directly.
- **Admission goes through the daemon.** The CLI sends `submit`, `config apply`, approval decisions, and cancellation over the local socket. The daemon runs the SQLite transaction and replies only after commit. The CLI never writes state directly.
- **Writes are serialized by SQLite.** Each admission opens a transaction, assigns a monotonic `seq`, commits, and then replies.

## Task states

```mermaid
stateDiagram-v2
  [*] --> queued: admission commit
  queued --> running: slot free and hub not paused
  queued --> cancelled: cancel
  running --> awaiting_approval: gate persisted
  awaiting_approval --> running: approved with current hash
  awaiting_approval --> failed: rejected or expired
  awaiting_approval --> cancelled: cancel
  running --> succeeded: process, validation, cleanup ok
  running --> failed: definitive error or timeout
  running --> cancelling: cancel
  cancelling --> cancelled: process reaped and cleanup ok
  running --> interrupted: restart or uncertain state
  cancelling --> interrupted: exit not confirmed
```

- A `queued` task that is cancelled is never started. The transition happens in one transaction.
- A `running` task receives SIGTERM to its process group. After a deadline it receives SIGKILL. The process is waited on once, cleanup runs, and the task ends `cancelled`.
- `interrupted` means the outcome is uncertain. The workspace goes to quarantine and the hub pauses. No automatic retry happens. Retrying means submitting a new task.

## Slot and dispatch

- At most one task is in `running`, `cancelling`, or `awaiting_approval` at any time. The slot is held until the process, validation, and cleanup finish, or until the approval resolves.
- A task waiting for approval has no live process. It keeps the slot so later tasks wait in FIFO order.
- Dispatch takes the lowest `seq` in `queued`. It happens only when the hub is not paused.
- Admission is accepted whenever the daemon is ready and the active configuration is valid. Without an active revision, admission fails with `NO_ACTIVE_CONFIG`.

## Admission and idempotency

- `--key` is optional and unique within its scope. For the MVP the scope is the local operator.
- The same key with a normalized-equal request returns the existing task. Its ID and `seq` are returned unchanged.
- The same key with a different request fails with `IDEMPOTENCY_CONFLICT` (exit 4).
- The comparison excludes the implicit revision. A later revision that removed the workflow still returns the original task.

## Configuration snapshots

- Each published configuration is an immutable revision in SQLite with a digest over its normalized content. Equivalent YAML and JSON produce the same digest.
- Each task pins the revision that was active at admission. Later publications do not change it.
- An `instructions_file` is read and stored in the revision at apply time. Editing the file afterwards does not affect queued tasks.
- Inputs are stored as data. They never change the profile, workspace path, executable, tools, or approval rules.

See [CONFIGURATION](CONFIGURATION.md) for the manifest.

## Process supervision

- Each attempt has an `attempt_id`. Every write for an attempt includes `WHERE attempt_id = ? AND ended_at IS NULL`. A late result from a closed attempt is rejected.
- The process starts in its own process group. Stdout and stderr are drained concurrently with per-record and total limits.
- Timeouts apply to the whole group. Escalation is SIGTERM, then SIGKILL after a bounded grace period.
- `Wait` is called exactly once per process.
- Validation (`project.check`) runs after the agent step and uses the same supervision rules.

## Workspace

- Each task gets its own workspace. The MVP plans a git worktree of the project root.
- Cleanup runs after validation, whether the task succeeded or was cancelled.
- If cleanup fails or the process group's exit cannot be confirmed, the workspace moves to quarantine and the task becomes `interrupted`. Quarantine is released by an operator; the exact mechanism is an open decision in ROADMAP.

## Approvals

- An `approval` step is a gate. Its `of` list names earlier steps whose evidence the operator reviews.
- Two kinds share one model: `checkpoint` (decides whether the next step runs) and `effect` (decides whether one external action runs).
- The approval subject is the canonical JSON of what would run. It binds the task, step, effect key, recipients (once they exist), and the digest of the evidence. The row stores `subject_hash`, `policy_rev`, `attempt_id`, `kind`, and `expires_at`.
- A decision is a conditional update: `WHERE id = ? AND state = 'pending' AND subject_hash = ?`. The first commit wins. A stale hash fails with exit 4.
- If the subject or the effective policy changes, a pending approval becomes `superseded`.
- `approvals.timeout` expires a pending approval. Expiry counts as rejection: the task ends `failed` with reason `approval_expired`, and the slot is released.
- `cancel` on an awaiting task ends the approval and the task.
- Invariant: no external effect runs unless an `approved` approval matches the current `subject_hash` and `policy_rev`.

For the MVP the only effect is `fake.notify`, which writes to a local table. Its effect key is `task_id + step_id + effect_id`. Repeating it after a restart does not create a second row.

## Trust model

- The MVP trusts the local operator. Only the operator can submit, approve, or cancel.
- The socket is owned by the operator's user with owner-only permissions. Processes running as the same user are not isolated from the operator. Owner-only permissions protect against other users, not against code running as the operator.
- `isolation: none` is valid only for manual runs started by the operator. Any future event source (Discord, IMAP, webhooks) must be denied for profiles without verifiable isolation.
- Agent steps must not receive credentials, database paths, or the daemon socket through their environment.

## Audit

- An append-only audit table records admissions, transitions, config publications, approval decisions, and recovery events.
- Each record carries the task, step, attempt, and revision IDs, a timestamp, and the operator identity.
- Records never include secret values. Prompts and full inputs are not copied into audit records by default.

## Recovery on startup

1. Acquire the state lock. Fail if another daemon holds it.
2. For each attempt without `ended_at`: mark its task `interrupted`, quarantine its workspace, and pause the hub.
3. Tasks in `awaiting_approval` are left intact. They are not `interrupted`, because no process is open.
4. Queued tasks are preserved in `seq` order. The hub stays paused until `goworker resume`.

## Invariants

1. At most one task is in `running`, `cancelling`, or `awaiting_approval`.
2. `seq` is unique and increasing. Dispatch takes the lowest queued `seq`.
3. Every success returned to a client follows a committed transaction.
4. Every terminal task has its cleanup recorded, or is `interrupted`.
5. A result is written only if its `attempt_id` is still open.
6. While the hub is paused, nothing is dispatched.
7. No external effect runs without a matching approved subject.

## Failure modes

| Situation | Outcome |
| --- | --- |
| Crash between commit and reply, then same `--key` | Same task ID, one task. |
| 20 concurrent submits | 20 distinct `seq` values, executed in that order. |
| Restart while `running` | `interrupted`, hub paused, queue intact. |
| `cancel` on `queued` | Process never starts. |
| Runner ignores SIGTERM | SIGKILL, cleanup, `cancelled`, next task dispatched. |
| Cleanup fails | `interrupted`, hub paused, no dispatch. |
| Restart while `awaiting_approval` | Still pending, no `interrupted`. |
| Approval with stale hash | Exit 4, approval `superseded`. |
