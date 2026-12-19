# Architecture

GoWorkerAI v2 runs one task at a time through local agent CLIs. The daemon owns durable state and keeps running across client disconnects. The CLI is an operator client over a private Unix socket.

| Package | Responsibility |
| --- | --- |
| `cmd/goworker` | Operator commands and exit status. |
| `client` | Typed Go client for the Unix control socket. |
| `internal/daemon` | Socket handlers, scheduler, execution, policy checks, Git workspaces, and recovery. |
| `internal/config` | Strict YAML and JSON loading, validation, snapshots, and input validation. |
| `internal/domain` | Durable task, approval, revision, and event records and task statuses. |
| `internal/runstore` | SQLite revisions, FIFO admission, attempt fencing, approvals, and audit events. |
| `internal/runner` | Fake runner, configured checks, Codex CLI, process supervision, and bounded output. |

A daemon owns its private state directory through an exclusive process lock. The scheduler selects work and runs steps serially. Socket handlers request state changes through the same run store. SQLite commits state changes and their audit events together before clients get success.

## Task flow

```mermaid
stateDiagram-v2
  [*] --> queued: admission committed
  queued --> running: active slot available
  queued --> cancelled: cancel
  running --> awaiting_approval: checkpoint committed
  awaiting_approval --> ready: approve or supersede
  awaiting_approval --> failed: reject or expire
  awaiting_approval --> cancelled: cancel
  ready --> running: new attempt
  ready --> cancelled: cancel
  running --> succeeded: workflow and cleanup complete
  running --> failed: step failed or authority changed
  running --> cancelling: cancel
  cancelling --> cancelled: process and cleanup complete
  running --> interrupted: recovery or uncertain outcome
  cancelling --> interrupted: termination or cleanup uncertain
```

Running, cancelling, awaiting approval, and ready each occupy the single slot. A waiting approval holds the slot with no agent process. The scheduler resumes eligible work before considering the next queued task. See [Durable task state](STATE.md) for the SQLite invariants.

## Admission and execution

Admission pins the active immutable revision and assigns a FIFO sequence. Retrying the same normalized request with the same local idempotency key returns the original task. Reusing the key with different inputs returns a conflict.

Each task uses a detached Git worktree created from the configured project. The runner starts commands with an argument vector and an allowlisted environment. It uses process groups, bounded output, deadlines, and signal escalation. The daemon keeps bounded logs and diff evidence under its state directory. It cleans up the worktree as part of completing an active attempt, or before subsequent dispatch when a waiting task terminates. Instructions, inputs, and evidence are sent to the agent CLI in its prompt.

An approval gate reviews evidence from earlier steps. The stored subject binds the current workspace snapshot and task policy. Approval requires the full subject hash. The daemon checks the workspace and active policy before accepting approval and rechecks both before approved work resumes. A stale hash or changed workspace returns a conflict on approval. A policy mismatch can supersede an unconsumed decision. The daemon also checks active policy before launching a task and between steps. See the [socket API](API.md) and [configuration](CONFIGURATION.md).

## Recovery and trust

On restart, the daemon marks an orphaned running or cancelling attempt as interrupted and pauses dispatch. Pending approvals and queued tasks remain durable. Uncertain termination or cleanup during execution can also interrupt a task and pause dispatch. An interrupted worktree can be left in place for investigation. The operator reconciles processes and workspaces before using `goworker resume`. The daemon does not retry interrupted tasks automatically.

The socket uses owner-only permissions. The runtime trusts the local operator. Other processes running under that same OS user are within that trust boundary. The audit records task transitions and gate decisions. It does not provide an independently authenticated operator identity for each decision. No real notification transport is part of the current runtime.
