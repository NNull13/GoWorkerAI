# Architecture

GoWorkerAI v2 runs one task at a time through local agent CLIs. The daemon owns durable state and keeps running across client disconnects. The CLI is an operator client over a private Unix socket.

## Package boundaries

The root module also contains the legacy entry point and `app/` packages. Keep v2 independent of the legacy application. The desktop preview builds as a separate Go module with embedded fixtures.

| Package | Responsibility |
| --- | --- |
| `cmd/goworker` | Composition root: builds `daemon.Deps` (store opener, Git workspace, agent registry, adapter specs) and starts the daemon. Runs local configuration checks, and translates operator requests into client calls and exit codes. |
| `client` | Typed Go client for the Unix control socket. |
| `internal/daemon` | Socket handlers, scheduler, execution, policy checks, and recovery. `Serve` takes its store opener, workspace, agent factory, and adapter specs as `Deps` and imports no adapter package. |
| `internal/config` | Strict YAML and JSON loading, validation against caller-supplied adapters, snapshots, input validation, and mapping to `internal/domain/workflow`. |
| `internal/domain/workflow` | Pure workflow, step, profile, and project types. |
| `internal/domain` | Durable task, approval, revision, and event records and task statuses. |
| `internal/runtime` | Consumer-owned runtime ports (`Agent` with its normalized `AgentEvent` stream, and `Workspace`) and sentinel errors. |
| `internal/adapters/storage/sqlite` | SQLite revisions, FIFO admission, attempt fencing, approvals, and audit events. |
| `internal/adapters/workspace/git` | Git worktrees, base commit, and diff evidence behind `runtime.Workspace`. |
| `internal/adapters/agents` | Agent registry plus one adapter per CLI: `fake` (scriptable, no credentials), `command` (configured checks), and `codex`. Each speaks the normalized event contract. |
| `internal/platform/process` | Process groups, SIGTERM-then-SIGKILL escalation, the environment allowlist (adapters add their own keys, for example `CODEX_HOME`), its own `ErrUncertain` that adapters translate to `runtime.ErrUncertain`, and bounded output and logs shared by adapters. It imports only the standard library. |
| `desktop` | Fixture hub preview with queue, events, approval evidence, and in-memory operator actions. |

- Keep domain rules and records independent of persistence, transport, and process execution. Keep SQLite queries and transactions in the store. The daemon coordinates transitions and their side effects.
- Keep the public `client` independent of `internal/`. Preserve the [wire contract](API.md) across refactors.
- Define small interfaces where the consuming code needs them. Introduce an adapter boundary with its first use. Wire dependencies at startup and put shared code in a package named for its responsibility.

`cmd/goworker` is the only place that names concrete adapters. It passes the SQLite opener, the Git workspace, the agent registry's constructor, and the registry's manifest specs to `daemon.Serve` as `daemon.Deps`, and it validates manifests and runs `doctor` from the same registry entries. Tests build `Deps` explicitly.

A daemon owns its private state directory through an exclusive process lock. The scheduler selects work and runs steps serially. Socket handlers request state changes through the same run store. SQLite commits state changes and their audit events together before clients get success.

## Extension boundaries

Apply these rules when extending the runtime.

- Agent adapters launch configured local CLIs, stream normalized events, and report bounded results. Keep provider flags and output parsing in the adapter. Add an adapter as a folder under `internal/adapters/agents` plus one `Entry` in that package's list. The entry holds the manifest descriptor, the constructor, an optional `Version` for `doctor`, and whether manifests may name the adapter (`command` stays internal). Keep workflow decisions in the runtime. The operator CLI exposes hub commands and can expose internal actions through runtime policy.
- Keep capabilities and context explicit per profile and step. Pass validated inputs and required prior evidence. Keep external tool and MCP access behind the configured capability boundary.
- Route external events through normal, idempotent task admission. Keep effect payloads and results auditable. Apply the configured approval policy before dispatching protected effects and surface uncertain outcomes for reconciliation.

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

Each task uses a detached Git worktree created from the configured project. Agent adapters start commands with an argument vector and an allowlisted environment. Each command runs in its own process group with bounded output, a deadline, and signal escalation. Git runs with the same allowlisted environment and process-group handling, so hooks never see daemon secrets. The daemon keeps bounded logs and diff evidence under its state directory. Diff evidence is capped at 4 MiB, and a larger diff fails the task. The daemon cleans up the worktree as part of completing an active attempt, or before subsequent dispatch when a waiting task terminates. Instructions, inputs, and evidence are sent to the agent CLI in its prompt.

An approval gate reviews evidence from earlier steps. The stored subject binds the current workspace snapshot and task policy. Approval requires the full subject hash. The daemon checks the workspace and active policy before accepting approval and rechecks both before approved work resumes. A stale hash or changed workspace returns a conflict on approval. A policy mismatch can supersede an unconsumed decision. The daemon also checks active policy before launching a task and between steps. See the [socket API](API.md) and [configuration](CONFIGURATION.md).

## Recovery and trust

On restart, the daemon marks an orphaned running or cancelling attempt as interrupted and pauses dispatch. Pending approvals and queued tasks remain durable. Uncertain termination or cleanup during execution can also interrupt a task and pause dispatch. An interrupted worktree can be left in place for investigation. The operator reconciles processes and workspaces before using `goworker resume`. The daemon does not retry interrupted tasks automatically.

The socket uses owner-only permissions. The runtime trusts the local operator. Other processes running under that same OS user are within that trust boundary. The audit records task transitions and gate decisions. It does not provide an independently authenticated operator identity for each decision. No real notification transport is part of the current runtime.
