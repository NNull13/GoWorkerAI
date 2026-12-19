# GoWorkerAI

GoWorkerAI is a local Go daemon that runs agent CLIs one task at a time. You submit work with the `goworker` CLI. The daemon stores tasks, configuration revisions, approvals, and audit records in SQLite, runs them in order, and reports results. Model inference always happens inside the provider's own CLI. GoWorkerAI does not call inference APIs itself.

## Status

The MVP is in progress on `develop`. Nothing below is implemented unless the table says so.

| Area | Status | Notes |
| --- | --- | --- |
| Design docs (this repo) | Done | `AGENTS.md`, `README.md`, `docs/`. |
| Daemon, CLI, SQLite store | Implemented | The fake smoke flow below passes. |
| Config validate, apply, revisions | Implemented | M1. [CONFIGURATION](docs/CONFIGURATION.md). |
| Fake runner | Implemented | M1. |
| Approval gates (`approval` steps) | Implemented | M2. `fake.notify` effects are not built yet. |
| Codex CLI adapter | Implemented, unverified | M3. Covered by tests with a fake `codex` script. Not yet run against an installed Codex CLI. |
| Legacy v1 (repository root) | Preserved | Not part of v2. Left untouched until a decision removes it. |

## Scope and trust model

- **Trusted local operator only.** Only the local operator enqueues work. An `isolation: none` profile is acceptable for manual, trusted runs.
- **One task at a time.** A single global slot runs one task. A task waiting for approval keeps the slot. Other tasks wait in FIFO order.
- **Durable by default.** A submit returns only after SQLite commits it. A repeated submit with the same `--key` returns the same task.
- **Recovery is explicit.** A task that was running when the daemon stopped unexpectedly becomes `interrupted`. The hub pauses until the operator runs `goworker resume`. Nothing retries automatically.

Read [ARCHITECTURE](docs/ARCHITECTURE.md) for the full design.

## Commands

Implemented commands. Global flag: `--state-dir DIR` selects the state directory. Without it, the CLI uses `GOWORKER_STATE_DIR`, then the user config directory plus `goworker` (for example `~/Library/Application Support/goworker` on macOS). The daemon holds an exclusive lock on it, so only one daemon can serve a state directory.

```text
go run ./cmd/goworker --state-dir DIR serve
go run ./cmd/goworker config validate FILE
go run ./cmd/goworker --state-dir DIR config apply FILE --expect none [--yes]
go run ./cmd/goworker --state-dir DIR config show
go run ./cmd/goworker --state-dir DIR submit fix --project backend --input request.json [--key KEY]
go run ./cmd/goworker --state-dir DIR list
go run ./cmd/goworker --state-dir DIR status TASK
go run ./cmd/goworker --state-dir DIR watch TASK
go run ./cmd/goworker --state-dir DIR cancel TASK
go run ./cmd/goworker --state-dir DIR resume
go run ./cmd/goworker --state-dir DIR doctor
go run ./cmd/goworker --state-dir DIR approvals list
go run ./cmd/goworker --state-dir DIR approvals show ID
go run ./cmd/goworker --state-dir DIR approve ID --hash HASH
go run ./cmd/goworker --state-dir DIR reject ID --reason "..."
```

- `config validate` works offline. It does not need a daemon.
- `config apply --expect none` publishes the first revision. Use `--expect REVISION` to publish over an existing one. If the active revision differs, the command fails with `REVISION_CONFLICT`.
- `config apply` over an existing revision fails with `AUTHORITY_CONFIRMATION` when the new manifest changes authority: a project (root or check), a profile's adapter, executable, native settings, or isolation, or what a workflow runs. Review the change, then repeat with `--yes`. Changing only instructions needs no confirmation.
- `config show` prints the active revision ID and its normalized manifest. `status TASK` prints one task.
- `approve` needs the full subject `hash`. Copy it from `approvals list` or `approvals show`. Prefix matching is an open decision in ROADMAP.
- `submit` needs a running daemon. Without one it exits with code 5.

### Exit codes

| Code | Meaning |
| --- | --- |
| 0 | Operation accepted, or `watch` ended in `succeeded`. |
| 1 | Internal error. |
| 2 | Invalid usage or configuration. |
| 3 | Task not found. |
| 4 | Key conflict, invalid transition, or stale hash. |
| 5 | Daemon not available. |
| 6 | Reserved: denied by policy. No command returns it yet; capabilities (T-009) will. |
| 10 | `watch` ended in `failed`. |
| 11 | `watch` ended in `cancelled`. |
| 12 | `watch` ended in `interrupted`. |

## Quickstart: fake smoke

The fake smoke flow needs no credentials and no installed agent CLI. Once the CLI exists, it is the first check to run.

1. Save this manifest as `fake.yaml`. Replace `/absolute/path/to/sandbox` with an existing Git repository that has at least one commit. The daemon creates a detached worktree of it for each task:

   ```yaml
   apiVersion: goworker/v1
   projects:
     sandbox:
       root: /absolute/path/to/sandbox
       check: {argv: ["true"], timeout: 1m}
   profiles:
     fake-dev:
       adapter: fake
       instructions: "Simulated run for smoke testing."
       isolation: none
       timeout: 1m
       native: {shell: none, mcp: []}
   workflows:
     demo:
       projects: [sandbox]
       inputs:
         issue: {type: string, required: true, max_bytes: 2000}
       steps:
         - {id: implement, type: agent, profile: fake-dev}
         - {id: test, type: check}
         - {id: review, type: approval, of: [implement, test]}
   approvals:
     timeout: 24h
   ```

2. Create `request.json`:

   ```json
   {"issue": "Smoke test."}
   ```

3. Run the flow (terminal 1 starts the daemon; terminal 2 runs the rest):

   ```text
   go run ./cmd/goworker config validate fake.yaml
   go run ./cmd/goworker --state-dir ./state serve
   go run ./cmd/goworker --state-dir ./state config apply fake.yaml --expect none
   go run ./cmd/goworker --state-dir ./state submit demo --project sandbox --input request.json --key smoke-1
   go run ./cmd/goworker --state-dir ./state watch TASK_ID
   go run ./cmd/goworker --state-dir ./state approvals list
   go run ./cmd/goworker --state-dir ./state approve APPROVAL_ID --hash HASH
   ```

   `config apply` and every command after it talk to the running daemon. `approve` needs the full `hash` from `approvals list`.

   The task should reach `awaiting_approval` after the fake implementation and check, wait for your decision, and then finish `succeeded`.

Expected result: the second `submit` with the same `--key` and the same request returns the same task ID.

## Documentation

- [AGENTS.md](AGENTS.md): rules for agents and contributors.
- [docs/ARCHITECTURE.md](docs/ARCHITECTURE.md): design, invariants, state machine, trust model.
- [docs/API.md](docs/API.md): control socket contract for the CLI, the desktop app, and other clients.
- [docs/CONFIGURATION.md](docs/CONFIGURATION.md): manifest, inputs, approvals, error codes.
- [docs/CONTRIBUTING.md](docs/CONTRIBUTING.md): workflow and commit rules.
