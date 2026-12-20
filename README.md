# GoWorkerAI

GoWorkerAI is a local Go daemon that runs agent CLIs one task at a time. You submit work with the `goworker` CLI. The daemon stores tasks, configuration revisions, approvals, and audit records in SQLite, runs them in order, and reports results. Model inference always happens inside the provider's own CLI. GoWorkerAI does not call inference APIs itself.

## Status

The MVP is in progress on `develop`.

| Area | Status | Notes |
| --- | --- | --- |
| Daemon, CLI, SQLite store | Implemented | Durable FIFO and a single active task. |
| Configuration and revisions | Implemented | See [Configuration](docs/CONFIGURATION.md). |
| Fake runner and approval gates | Implemented | The smoke flow below runs without credentials. |
| Codex CLI adapter | Fixture-tested | A smoke run with the installed CLI is pending. |
| Desktop | Read-only fixture preview | See the [macOS desktop guide](desktop/README.md). |
| Legacy v1 (repository root) | Preserved | Separate from the v2 CLI. |

## Scope and trust model

- **Trusted local operator only.** Only the local operator enqueues work. An `isolation: none` profile is acceptable for manual, trusted runs.
- **One task at a time.** A single global slot runs one task. A task waiting for approval keeps the slot. Other tasks wait in FIFO order.
- **Durable by default.** A submit returns only after SQLite commits it. A repeated submit with the same `--key` returns the same task.
- **Recovery is explicit.** A task that was running when the daemon stopped unexpectedly becomes `interrupted`. The hub pauses until the operator runs `goworker resume`. Nothing retries automatically.

See [Architecture](docs/ARCHITECTURE.md) for how the runtime works.

## Commands

Implemented commands. Global flag: `--state-dir DIR` selects the state directory. Without it, the CLI uses `GOWORKER_STATE_DIR`, then the user config directory plus `goworker` (for example `~/Library/Application Support/goworker` on macOS). The daemon holds an exclusive lock on it, so only one daemon can serve a state directory.

```text
go run ./cmd/goworker --state-dir DIR serve
go run ./cmd/goworker config validate FILE
go run ./cmd/goworker --state-dir DIR config apply FILE --expect REVISION [--yes]
go run ./cmd/goworker --state-dir DIR config show
go run ./cmd/goworker --state-dir DIR submit WORKFLOW --project PROJECT [--input FILE|-] [--key KEY]
go run ./cmd/goworker --state-dir DIR list
go run ./cmd/goworker --state-dir DIR status TASK
go run ./cmd/goworker --state-dir DIR watch TASK
go run ./cmd/goworker --state-dir DIR cancel TASK
go run ./cmd/goworker --state-dir DIR resume
go run ./cmd/goworker --state-dir DIR doctor [FILE]
go run ./cmd/goworker --state-dir DIR approvals list
go run ./cmd/goworker --state-dir DIR approvals show ID
go run ./cmd/goworker --state-dir DIR approve ID --hash HASH [--reason REASON]
go run ./cmd/goworker --state-dir DIR reject ID --reason "..."
```

- `config validate` works offline. It does not need a daemon.
- `config apply --expect none` publishes the first revision. Use `--expect REVISION` to publish over an existing one. If the active revision differs, the command fails with `REVISION_CONFLICT`.
- `config apply` over an existing revision fails with `AUTHORITY_CONFIRMATION` when the new manifest changes execution authority. Review the reported changes, then repeat with `--yes`. Changing only instructions needs no confirmation. See [Configuration](docs/CONFIGURATION.md#publishing).
- `config show` prints the active revision ID and its normalized manifest. `status TASK` prints one task.
- `doctor` checks executables from the active revision. Pass a manifest file to run the check offline. Codex is resolved from `PATH` when the manifest omits its executable override.
- `submit --input -` reads JSON from stdin. Omitting `--input` submits an empty JSON object.
- `approve` needs the full subject `hash`. Copy it from `approvals list` or `approvals show`.
- `submit` needs a running daemon. Without one it exits with code 5.

### Exit codes

These are the exit codes of the built `goworker` binary. The `go run` wrapper reports a nonzero child status as `exit status N`.

| Code | Meaning |
| --- | --- |
| 0 | Operation accepted, or `watch` ended in `succeeded`. |
| 1 | Internal error. |
| 2 | Invalid usage, request, inputs, or configuration. |
| 3 | Task, approval, or active configuration missing. |
| 4 | Revision conflict, authority confirmation required, key conflict, invalid transition, or stale approval evidence or policy. |
| 5 | Daemon not available. |
| 6 | Reserved: denied by policy. The current daemon does not return it. |
| 10 | `watch` ended in `failed`. |
| 11 | `watch` ended in `cancelled`. |
| 12 | `watch` ended in `interrupted`. |

## Quickstart: fake smoke

The fake smoke flow needs no credentials and no installed agent CLI.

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

3. From the checkout, validate the manifest, then start the daemon in terminal 1. Replace `/tmp/goworker-smoke` in both terminals with a new state directory at a short absolute path.

   ```text
   go run ./cmd/goworker config validate fake.yaml
   go run ./cmd/goworker --state-dir /tmp/goworker-smoke serve
   ```

4. In terminal 2, apply, submit, and check the approval. If the approval list is empty, run it again after the task reaches `awaiting_approval`.

   ```text
   go run ./cmd/goworker --state-dir /tmp/goworker-smoke config apply fake.yaml --expect none
   go run ./cmd/goworker --state-dir /tmp/goworker-smoke submit demo --project sandbox --input request.json --key smoke-1
   go run ./cmd/goworker --state-dir /tmp/goworker-smoke approvals list
   go run ./cmd/goworker --state-dir /tmp/goworker-smoke approve APPROVAL_ID --hash HASH
   go run ./cmd/goworker --state-dir /tmp/goworker-smoke watch TASK_ID
   ```

   Use the returned task ID and the pending approval's ID and full hash. The task should reach `awaiting_approval` after the fake implementation and check, then finish `succeeded` after approval. Repeat the same `submit` to verify that the daemon returns the original task ID.

## Install

The `goworker` CLI and daemon ship as one binary for macOS and Linux (amd64 and arm64). Windows is not supported yet.

- **Release binary.** Download the archive for your platform and `checksums.txt` from the [GitHub releases](https://github.com/NNull13/GoWorkerAI/releases), verify it with `shasum -a 256 -c checksums.txt --ignore-missing`, extract it, and move `goworker` onto your `PATH`.
- **Homebrew tap.** Once the tap is published: `brew install --cask TAP_OWNER/TAP_NAME/goworker` (the owner and tap names are placeholders until then).
- **`go install`.** With Go 1.27 or later: `go install github.com/NNull13/GoWorkerAI/cmd/goworker@latest`.

Releases do not include the desktop app. Build it from source as described in the [desktop guide](desktop/README.md). The resulting `.app` is unsigned and not notarized, so macOS Gatekeeper blocks the first launch. Right-click the app and choose **Open**, or remove the quarantine attribute: `xattr -dr com.apple.quarantine /path/to/GoWorkerAI.app`.

## Documentation

- [AGENTS.md](AGENTS.md): rules for agents and contributors.
- [docs/ARCHITECTURE.md](docs/ARCHITECTURE.md): design, invariants, state machine, trust model.
- [docs/API.md](docs/API.md): current control socket contract.
- [CHANGELOG.md](CHANGELOG.md): user-visible changes.
- [docs/CONFIGURATION.md](docs/CONFIGURATION.md): manifest, inputs, approvals, error codes.
- [docs/STATE.md](docs/STATE.md): durable state and recovery.
- [docs/CONTRIBUTING.md](docs/CONTRIBUTING.md): workflow and commit rules.
