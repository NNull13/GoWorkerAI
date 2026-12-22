# GoWorkerAI

GoWorkerAI is a local, provider-neutral hub for coordinating multi-agent teams (`Codex`, `Claude Code`, `Antigravity`, and a credential-free `fake` runner) through declarative text-and-config workflows, strict guardrails, and full SQLite audit trails. Model inference always happens inside each provider's own CLI—GoWorkerAI does not call inference APIs itself. Instead, it gives the human pilot one place to define agent teams and workflows, supervise progress, review gated evidence, and survive single-provider blind spots or token/quota limits.

## Why GoWorkerAI

- **Provider-neutral multi-agent teams.** Combine different agent CLIs in one workflow (for example, implement with one provider and review with another) without locking your process to a single vendor.
- **Human-on-the-Loop supervision.** Agents work autonomously inside isolated Git worktrees and capability boundaries, pausing at explicit approval gates with diff and check evidence before delivering results.
- **Token-frugal & quota-resilient.** Tasks run with isolated context (no cross-task memory bleed), exchange bounded handoffs rather than free-form agent chat, and pause as `paused` with an automatic `resume_at` schedule instead of failing when a subscription window runs out.
- **Declarative & auditable.** Workflows, permissions, and team roles live in versioned configuration revisions, and every state transition, tool call, usage figure, and approval decision is recorded in SQLite.

## Status

The MVP is in progress on `develop`.

| Area | Status | Notes |
| --- | --- | --- |
| Daemon, CLI, SQLite store | Implemented | Durable FIFO and a single active task. |
| Configuration and revisions | Implemented | See [Configuration](docs/CONFIGURATION.md). |
| Fake agent and approval gates | Implemented | The smoke flow below runs without credentials. |
| Codex CLI adapter | Smoke-tested | Reports commands and token usage. A fix task with the installed CLI ran through check, approval, and delivery. |
| Antigravity adapter | macOS | Runs agy under the macOS sandbox. Checked against agy 1.6.1. |
| Claude Code adapter | Smoke-tested | Runs steps under the profile's `access` and `network`: reviews with `Read`, `Grep`, and `Glob`, edits with `Edit` and `Write`, and commands inside Claude Code's command sandbox. |
| Desktop | Live view of the daemon: queue, events, approvals, and operator actions | macOS and Linux. See the [desktop guide](desktop/README.md). |

## Scope and trust model

- **Trusted local operator only.** Only the local operator enqueues work. An `isolation: none` profile is acceptable for manual, trusted runs.
- **One running task at a time.** A single global slot runs one task. A task waiting for approval does not hold it, so a task on another project can run meanwhile. A project has at most one unfinished task (running, waiting for approval, ready, or paused for a usage limit); further tasks for it wait in the queue. Eligible tasks start in FIFO order, with approved work that is ready to continue first.
- **Durable by default.** A submit returns only after SQLite commits it. A repeated submit with the same `--key` returns the same task.
- **Recovery is explicit.** A task that was running when the daemon stopped unexpectedly becomes `interrupted`. The hub pauses until the operator inspects and reconciles the interruption, then runs `goworker resume`. Nothing retries automatically.

See [Architecture](docs/ARCHITECTURE.md) for how the runtime works.

## Commands

Implemented commands. Global flag: `--state-dir DIR` selects the state directory. Without it, the CLI uses `GOWORKER_STATE_DIR`, then the user config directory plus `goworker` (for example `~/Library/Application Support/goworker` on macOS). The daemon holds an exclusive lock on it, so only one daemon can serve a state directory.

```text
go run ./cmd/goworker --state-dir DIR serve
go run ./cmd/goworker help --agent
go run ./cmd/goworker init [--dir DIR] [--template basic|coordinator] [--force]
go run ./cmd/goworker config validate FILE
go run ./cmd/goworker --state-dir DIR config apply FILE --expect REVISION|none|current [--yes]
go run ./cmd/goworker --state-dir DIR config show
go run ./cmd/goworker --state-dir DIR submit WORKFLOW --project PROJECT [--input FILE|-] [--key KEY]
go run ./cmd/goworker --state-dir DIR list [--all] [--before TASK] | --commit COMMIT
go run ./cmd/goworker --state-dir DIR status [TASK]
go run ./cmd/goworker --state-dir DIR watch TASK
go run ./cmd/goworker --state-dir DIR cancel TASK
go run ./cmd/goworker --state-dir DIR repin TASK
go run ./cmd/goworker --state-dir DIR cancel TASK [--tree]
go run ./cmd/goworker --state-dir DIR pause [--reason TEXT]
go run ./cmd/goworker --state-dir DIR recover show|discard|keep|retry TASK
go run ./cmd/goworker --state-dir DIR resume [--force]
go run ./cmd/goworker --state-dir DIR autonomy pause [--reason TEXT] | resume
go run ./cmd/goworker --state-dir DIR usage [--days N]
go run ./cmd/goworker --state-dir DIR whoami
go run ./cmd/goworker --state-dir DIR token create NAME [--expires DURATION] | list | revoke NAME
go run ./cmd/goworker --state-dir DIR report TASK [--json]
go run ./cmd/goworker --state-dir DIR diff TASK
go run ./cmd/goworker --state-dir DIR eval run WORKFLOW --profile P [--cases DIR] [--out FILE]
go run ./cmd/goworker --state-dir DIR storage stats
go run ./cmd/goworker --state-dir DIR storage prune [--older-than DURATION] [--max-bytes N] [--dry-run]
go run ./cmd/goworker --state-dir DIR doctor [FILE]
go run ./cmd/goworker --state-dir DIR approvals list
go run ./cmd/goworker --state-dir DIR approvals show ID
go run ./cmd/goworker --state-dir DIR inbox [--json]
go run ./cmd/goworker --state-dir DIR next [--json]
go run ./cmd/goworker --state-dir DIR approve TASK|APPROVAL [--hash HASH] [--reason TEXT]
go run ./cmd/goworker --state-dir DIR reject TASK|APPROVAL --reason "..."
go run ./cmd/goworker --state-dir DIR deliver TASK [--into BRANCH] [--squash|--merge] [--keep-branch] [--dry-run] [--confirm-protected BRANCH]
go run ./cmd/goworker agent help|tools [query]|describe <tool>|call <tool> --json <json|->|task submit --workflow W --inputs <json|->|task status <id>|note <text|->|mcp
go run ./cmd/goworker --state-dir DIR request-changes TASK|APPROVAL [--hash HASH] (--feedback TEXT|- | --feedback-file FILE|-)
```

- `help --agent` prints a condensed [operating guide](docs/OPERATING.md) as plain text. It works offline. The operator MCP server (`goworker mcp`) sends the same text as its `initialize` instructions.
- `init` writes `goworker.yaml` at the Git root of `--dir` (default: the current directory) and never overwrites it without `--force`. It works offline and needs no daemon. See [Configuration](docs/CONFIGURATION.md#generated-manifest-goworker-init).
- `config validate` works offline. It does not need a daemon.
- `config apply --expect none` publishes the first revision. Use `--expect REVISION` to publish over an existing one. If the active revision differs, the command fails with `REVISION_CONFLICT`. `--expect current` reads the active revision and sends its ID, so you do not copy it. With no active revision it behaves like `none`. A publish by someone else between the read and the write still fails with `REVISION_CONFLICT`.
- `config apply` over an existing revision fails with `AUTHORITY_CONFIRMATION` when the new manifest changes execution authority. Review the reported changes, then repeat with `--yes`. Changing only instructions needs no confirmation. See [Configuration](docs/CONFIGURATION.md#publishing).
- `config show` prints the active revision ID and its normalized manifest. `list` prints the unfinished tasks and the newest 200 finished ones with clipped `inputs`, and says on stderr when older finished tasks remain: read them with `list --before TASK`. `list --commit COMMIT` finds the task a commit came from, in the whole history: commits carry no task ID. `status TASK` prints the full `inputs`. `list` and `status TASK` show each task's `source` and, for a task launched by another task, its `parent_id`. `status TASK` also lists the tasks it launched in `children`. `status` with no argument prints the hub snapshot: `paused`, the running tasks in `active_tasks`, `max_slots`, `queued` and `revision`.
- Every command prints its usage line on `-h` or `--help` (exit 0) and after an argument error (exit 2).
- `status TASK` adds `reviews` to its JSON for each step whose typed handoff has a `verdict`: the `step`, the `verdict`, and its `findings`. It also writes each verdict and its findings as text to stderr.
- `token create NAME` makes a token for an external agent and prints only the path of its file. `GOWORKER_OPERATOR_TOKEN_FILE` makes any command use that file, and `whoami` prints who you are to the daemon. See [Security](docs/SECURITY.md#scoped-tokens).
- `diff TASK` prints the latest diff a step of the task stored, the one an approval shows. It exits with code 3 when the task has none.
- `report TASK` prints the audit report of a task and the tasks it launched as tables: the task row, the brief and choices of a coordinator, each step with its member, wait, duration and tokens, check results and repairs, handoff and report excerpts, approvals with feedback and revisions, out-of-scope notes, and totals for the task and its tree. `--json` prints the same report as JSON. See [Task report](docs/API.md#task-report).
- `watch TASK` replays the task's audit events, then follows live agent output and state changes until the task finishes. Stdout carries one JSON object per line.
- `wait TASK... [--until attention|terminal] [--any|--all] [--timeout DURATION]` blocks until the tasks end, so a script need not poll `status`. `terminal` (the default) means `succeeded`, `failed`, `cancelled`, `interrupted` or `rejected`. `attention` also ends when a task waits for a person: it is `awaiting_approval`, or `paused` with no resume time (a login or a repin), as `inbox` lists it. A pause that ends by itself, like a spent provider limit or budget, does not count. `--all` (the default) waits for every task and `--any` for the first. It prints one JSON line per task with `id`, `status`, `reason` and, when the inbox has commands for it, `next_actions`. It exits 0 when the condition holds, 14 when `--timeout` passes first (the lines show the last state read), and 3 when a task does not exist. Ctrl-C stops it. Like `watch`, it exits 5 if the daemon goes away.
- `doctor` checks executables from the active revision. Pass a manifest file to run the check offline. Codex, Claude Code and Antigravity are resolved from `PATH` when the manifest omits their executable override. Every profile row shows the effective `access`, `network`, and the CLI `flags` that enforce them. For `codex` and `claude` profiles it also prints `auth`, the CLI's sign-in state, without spending tokens or printing the account.
- `submit --input -` reads JSON from stdin. Omitting `--input` submits an empty JSON object.
- `inbox` lists what needs you, in order: a paused autonomy, pending approvals, then open failures (`failed` or `interrupted`, not handled), then work that could not be delivered into a branch, then `paused` tasks: those that wait for you (a repin or a login) first, then by `resume_at`. Each item shows the exact commands that resolve it; `--json` prints the items with their `next_actions`. `next` prints only the first item, or `Nothing needs you.` (`null` with `--json`).
- `approve`, `reject`, `request-changes` and `approvals show` accept a task ID and act on its single pending approval with its current hash, or an approval ID as before. `--hash` takes the full hash or a prefix of at least 12 characters; a hash that is not a prefix of the current one exits with code 4. `approve TASK` without `--hash` shows the step evidence and asks y/N on a terminal, and requires `--hash` without one. `approvals show` prints the ready-to-run `approve` and `reject` commands on stderr for a pending approval, repeating `--state-dir` when you passed it. Stdout stays the approval JSON. It also prints `revisions: N of M requested` and, while revisions remain, the `request-changes` command.
- `request-changes` does not end the task. It asks the agent step that produced the reviewed evidence to run again with your feedback (at most 8 KiB, from `--feedback` or `--feedback-file`, where `-` reads stdin for either). The provider session continues when one was stored, the checks run again, and a new approval opens for the new evidence. Each gate allows `max_revisions` requests (default 2). A request beyond the limit exits with code 4 and leaves the approval pending, so you can still approve or reject. See [Configuration](docs/CONFIGURATION.md#approval-steps-and-revisions).
- `deliver` merges the work of a succeeded task into a local branch, by default the one its workspace started from, after running the project check on the merged result. It never pushes and refuses a checkout with uncommitted changes. Into a protected branch (`main` and `master` by default) it asks you to type the branch name; without a terminal, pass `--confirm-protected BRANCH`. See [Delivery into a branch](docs/CONFIGURATION.md#delivery-into-a-branch).
- `eval list` lists the local golden cases; `eval run` evaluates an approval-free workflow against them. See [Workflow evaluation](docs/EVALS.md).
- `usage` prints per-attempt token and cost figures and per-day totals as JSON for the last `N` days (default 7, at most 90). An unknown figure is `null`, never `0`. See [Usage](docs/API.md#usage).
- `storage stats` reports artifact disk usage (total bytes, file count, eligible bytes, protected bytes) as JSON. `storage prune` deletes eligible artifact files of `succeeded`, `failed`, and `cancelled` tasks older than `--older-than` first, then the oldest remaining eligible files until total bytes do not exceed `--max-bytes`. Pass `--dry-run` to preview deletions without modifying files or audit events. See [Storage retention](docs/API.md#storage-retention).
- `recover show TASK` reports the kept worktree, whether it has uncommitted changes (or why that is unknown), recent events, process-group state, and available actions. `recover discard TASK` removes the worktree; `recover keep TASK` commits its contents on `goworker/TASK-recovered` using the project Git identity and removes the worktree; `recover retry TASK` queues a new task with the same workflow, project, and inputs. Each choice reconciles the old task. Review possible orphan processes: the recorded process-group state can be `unknown`. `resume` refuses while any interruption is unreconciled; `resume --force` overrides that check and records the override.
- `pause` is a hand brake: the daemon stops starting new work, tasks already running finish, and `resume` lifts it. `cancel TASK --tree` cancels a task and every task it launched, printing their IDs. The desktop app has the same controls: **Pause all** in the header and the cockpit, and **Cancel mission** on a task that launched others, which lists what it will cancel and asks first.
- A provider usage limit pauses the task as `paused` (reason `provider_limit` or `retry_window`) instead of failing it. It frees the slot and queues again at the resume time. `watch` keeps following it. Cancel works while it is paused.
- A configuration change to the authority of the step a task runs next pauses the task with the reason `config_changed`, keeping its workspace and finished steps. `config apply` lists those tasks before you confirm with `--yes`. `repin TASK` moves the task to the active configuration and runs the rest of it there.
- `autonomy pause` is the kill switch for unattended work: no automatic approvals, coordinator wakes, or trigger admissions until `autonomy resume`, while your own actions keep working. See [Autonomy pause](docs/CONFIGURATION.md#autonomy-pause).
- A spent daily budget of the rails keeps new tasks queued and pauses a running task (reason `budget`) until the next day. See [Daily budgets](docs/CONFIGURATION.md#daily-budgets).
- `submit` needs a running daemon. Without one it exits with code 5.

### Exit codes

These are the exit codes of the built `goworker` binary. The `go run` wrapper reports a nonzero child status as `exit status N`.

| Code | Meaning |
| --- | --- |
| 0 | Operation accepted, or `watch` ended in `succeeded`. |
| 1 | Internal error. |
| 2 | Invalid usage, request, inputs, or configuration. |
| 3 | Task, approval, or active configuration missing. |
| 4 | Revision conflict, authority confirmation required, key conflict, invalid transition, stale approval evidence or policy, or no revisions left at an approval. |
| 5 | Daemon not available. |
| 6 | Not allowed (missing or stale operator token, an action a scoped token leaves to a person, unauthorized agent token, agent token on an operator route, or tool denied by policy). |
| 10 | `watch` ended in `failed`. |
| 11 | `watch` ended in `cancelled`. |
| 12 | `watch` ended in `interrupted`. |
| 13 | `watch` ended in `rejected`. |
| 14 | `wait` timed out before its condition held. |

## Quickstart: fake smoke

The fake smoke flow needs no credentials and no installed agent CLI. You need a Git repository with at least one commit. The daemon creates a detached worktree of it for each task.

1. From the GoWorkerAI checkout, generate a manifest for your repository. `init` finds the Git root, picks a check command (`go test ./...`, `npm test`, `pytest`, or `cargo test`; otherwise a placeholder that fails until you edit it), and writes `goworker.yaml` there with the `fix-issue`, `write-tests`, and `review-only` workflows on the `fake` profile. It refuses to overwrite an existing file unless you pass `--force`.

   ```text
   go run ./cmd/goworker init --dir /path/to/repo
   go run ./cmd/goworker config validate /path/to/repo/goworker.yaml
   ```

   The project ID is the repository directory name, for example `repo`. The command prints it.

2. For this smoke test, replace the project's `check` line in `goworker.yaml` with the following. The fake adapter only reports output, so the check creates a file in the task worktree for approval.

   ```yaml
   check: {argv: ["/bin/sh", "-c", "echo 'Smoke test passed.' > smoke-result.txt"], timeout: 10m}
   ```

   Create `request.json`:

   ```json
   {"issue": "Smoke test."}
   ```

3. Start the daemon in terminal 1. Replace `/tmp/goworker-smoke` in both terminals with a new state directory at a short absolute path.

   ```text
   go run ./cmd/goworker --state-dir /tmp/goworker-smoke serve
   ```

4. In terminal 2, apply, submit, and check the approval. `--expect current` publishes over whatever revision is active (or the first one). If the approval list is empty, run it again after the task reaches `awaiting_approval`.

   ```text
   go run ./cmd/goworker --state-dir /tmp/goworker-smoke config apply /path/to/repo/goworker.yaml --expect current
   go run ./cmd/goworker --state-dir /tmp/goworker-smoke submit fix-issue --project repo --input request.json --key smoke-1
   go run ./cmd/goworker --state-dir /tmp/goworker-smoke approvals list
   go run ./cmd/goworker --state-dir /tmp/goworker-smoke approvals show APPROVAL_ID
   go run ./cmd/goworker --state-dir /tmp/goworker-smoke approve APPROVAL_ID --hash HASH
   go run ./cmd/goworker --state-dir /tmp/goworker-smoke watch TASK_ID
   ```

   `approvals show` prints the approval as JSON on stdout. For a pending approval it also prints the exact `approve` command with the full hash and the `reject` command on stderr. The task should reach `awaiting_approval` after the fake implementation and check, then finish `succeeded` after approval. Repeat the same `submit` to verify that the daemon returns the original task ID.

5. `watch` includes agent messages and usage in its JSON transcript. For example, the fake agent emits a line like this one.

   ```json
   {"seq":4,"task_id":"t_0001","kind":"agent_message","step":0,"data":{"attempt_id":"d38f33d5-802b-49f6-ac14-f8f85849aa77","step_id":"implement","text":"fake: ok (prompt 120 bytes, sha256 c074b4a1d223)"},"at":"2026-12-20T12:00:00Z"}
   ```

   Run `watch` in another terminal before approving to follow events as they arrive. After delivery, `watch` prints the branch, its short commit ID, and the checkout command on stderr. Replace `TASK_ID` with the ID from `submit` to check out the branch and see `smoke-result.txt`.

   ```sh
   git -C /path/to/repo switch goworker/TASK_ID
   ```

To use a real agent, uncomment the `codex` profile in the generated manifest and point the workflows at it. See the [example workflows](examples/README.md) and [Configuration](docs/CONFIGURATION.md).

### Quickstart with a coordinator team

With the Codex and Claude Code CLIs installed and signed in, generate and validate a team manifest from the GoWorkerAI checkout.

```sh
go run ./cmd/goworker init --template coordinator --dir /path/to/repo
go run ./cmd/goworker config validate /path/to/repo/goworker.yaml
```

Review the detected check and optional model settings before applying the manifest. Submit `coordinate` with a plain-text `brief` to let the coordinator queue up to five implementation or frontend tasks for human approval. See [Coordinator template](docs/CONFIGURATION.md#coordinator-template).

## Install

The `goworker` CLI and daemon ship as one binary for macOS and Linux (amd64 and arm64). Windows is not supported yet.

- **Release binary.** After the first release is published, download the archive for your platform and `checksums.txt` from the [GitHub releases](https://github.com/NNull13/GoWorkerAI/releases). Verify the archive with `shasum -a 256 -c checksums.txt --ignore-missing` (macOS) or `sha256sum --ignore-missing -c checksums.txt` (Linux). Extract it and move `goworker` onto your `PATH`. The binary is unsigned and not notarized, so macOS Gatekeeper quarantines a downloaded copy. Remove the attribute before the first run: `xattr -d com.apple.quarantine goworker`.
- **Docker (Linux).** Build the image from the repository root with `docker build -t goworker:local .` and run the daemon in a container. See [Docker](docs/DOCKER.md).
- **From source.** With Go 1.27 or later, install from a checkout of `develop`:

  ```sh
  git clone --branch develop https://github.com/NNull13/GoWorkerAI.git
  cd GoWorkerAI
  go install ./cmd/goworker
  ```

- **`go install` without a checkout.** `go install github.com/NNull13/GoWorkerAI/cmd/goworker@develop` installs the current `develop` branch. `@latest` does not work yet: the repository has no release tags. It will work after the first tagged release.

### Desktop

With a configuration published, the desktop app can submit work, stream the transcript, review and decide approvals, and copy the checkout command for a delivered branch. The interface is in English by default; use the EN | ES switch in the header to change it. Follow the [desktop fake smoke flow](desktop/README.md#fake-smoke-from-the-app) to submit, watch, and approve a task from the app.

Releases do not include the desktop app. Build it from source on macOS or Linux as described in the [desktop guide](desktop/README.md). On macOS `desktop/package-macos.sh` builds an ad-hoc signed `.app` that is not notarized; see [Application bundle](desktop/README.md#application-bundle) before copying it to another Mac.

## Run as a service

Use an installed `goworker` binary at a stable path. The service manager starts the daemon in your user session and keeps it running after you close the terminal. Stop any foreground instance using the same state directory before installing.

```sh
goworker service install
goworker service status
goworker service uninstall
```

Install starts the service and enables it for future user sessions. macOS uses a launchd LaunchAgent and Linux uses the systemd user manager. Status reports whether the service file is installed, whether the service manager reports it running, and whether the selected daemon socket answers.

To use a custom state directory, pass `--state-dir DIR` before `service install` and use the same directory for status and other daemon commands. Standard output and errors go to `logs/daemon.log` inside that directory. Run `service uninstall` to stop the daemon and remove the service definition. The state directory and logs are kept.

While tasks run, the daemon keeps a Mac awake (see `keep_awake` in [Configuration](docs/CONFIGURATION.md#top-level-keys)); other systems are unaffected.

## Documentation

- [AGENTS.md](AGENTS.md): rules for agents and contributors.
- [docs/OPERATING.md](docs/OPERATING.md): drive a task from submission to delivery, in one page.
- [docs/ARCHITECTURE.md](docs/ARCHITECTURE.md): design, invariants, state machine, trust model.
- [docs/API.md](docs/API.md): current control socket contract.
- [docs/SECURITY.md](docs/SECURITY.md): operator token, what agents receive, and residual risk.
- [CHANGELOG.md](CHANGELOG.md): user-visible changes.
- [docs/CONFIGURATION.md](docs/CONFIGURATION.md): manifest, inputs, approvals, error codes.
- [docs/STATE.md](docs/STATE.md): durable state and recovery.
- [docs/CONTRIBUTING.md](docs/CONTRIBUTING.md): workflow and commit rules.

The v1 application was removed from `develop`. It remains in the `master` branch history and will be tagged `legacy/v1`.
