# Changelog

User-visible changes on `develop`.

## Unreleased

- Polished the desktop Cockpit: the team loads at startup and follows the live feed, so agents and lanes are right from the first screen; an approval in **Needs your attention** has Approve, Request changes, and Reject (they open the Work approval card, which asks for the confirmation), and other items offer localized Repin, Resume, and Cancel, with **Copy command** only for what the desktop cannot do; "paused for quota" and "Quota pause" now read "paused" and "Pause"; the timeline has one lane per member and bars start at the step's real start (a step with no known start draws no bar); agent lanes show tokens like the Team cards; the Providers card leaves out a provider that no member or profile uses, such as `fake`; the approval card counts steps like the step strip and shows the check that passed; the Dispatch panel shows only while the hub is paused, and **Pause all** in the header pauses without a reason.
- Added review rounds: an agent step with `rework: {step, when: {field, equals}, max_rounds}` sends an earlier step's work back with its findings as reviewer feedback when its handoff verdict asks for changes, up to `max_rounds` (default 2) counted across pauses and restarts, and records `review_revise`. Approvals in `GET /approvals`, `GET /inbox`, `goworker inbox`, and the desktop decision panel show the reviewer's `verdict` and `findings`, so a verdict that still asks for changes is visible without reading logs. See [Configuration](docs/CONFIGURATION.md#review-rounds).
- A daemon that is still shutting down no longer removes the operator token of a newer daemon on the same state directory.
- Kept running tasks alive across configuration changes: each step's authority is now checked against what that step runs, so new workflows, profiles, or team members no longer fail in-flight tasks. A task whose next step really changed is paused with the reason `config_changed`, keeping its workspace and finished steps, until `goworker repin TASK`, `POST /tasks/{id}/repin`, the `task_repin` operator MCP tool, or the desktop **Continue with the current configuration** button moves it to the active configuration. `config apply` and the desktop confirmation list the tasks a publication would hold (`stops`). An approval is superseded only when the approval step itself changed; a quota-paused task whose step changed pauses for a repin instead of failing with `policy_changed`. The `paused_quota` status is now `paused` (event kind too), and its `reason` says why: `provider_limit` or `retry_window` (with `resume_at`), `login_required`, or `config_changed` (no `resume_at`). `GET /inbox` lists every paused task as kind `paused` with the command that resolves it, and the CLI and desktop say what to do per reason.
- Added an optional `check.lint` command to a project check, for example `check: {argv: [go, test, ./...], lint: {argv: [golangci-lint, run], timeout: 5m}}`. It runs after the check command passes, fails the check with its output when it exits nonzero, and its failures always count as in scope. Changing it changes the project's authority. See [Configuration](docs/CONFIGURATION.md).
- Added the `github` trigger source: it polls a repository's issue label events through the logged-in `gh` command line and starts a workflow when a collaborator with write access puts the configured label on an open issue, including when opening it. It only reads, so nothing is written back to GitHub, and the manifest holds no token. See [Configuration](docs/CONFIGURATION.md#triggers). The desktop app labels these triggers on the workflow cards.
- Kept a Mac awake while the daemon has running or queued work: on macOS the daemon holds a `caffeinate -i` assertion and releases it when idle or while work only waits for approval, quota, or you. It is on by default; set `keep_awake: false` in the manifest to turn it off. Other systems are unaffected. See [Configuration](docs/CONFIGURATION.md).
- Fixed the desktop app's cockpit, lanes, and timeline showing "0 working" and "Unassigned" while members were running tasks: they now follow each member's `running` list. The Providers card says **Signed in** instead of **Available**, because the daemon only learns a quota is spent when a task hits it. A failed task that you resubmitted no longer counts as needing attention, in the desktop app and in `goworker inbox`. Task detail wraps a long brief and closes the gaps around its fields, shows an agent step and its check as one step named by its id and member, and loads the task's full history when selected. "Needs you" in the cockpit now comes from `GET /inbox`, with each item's reason and copyable commands. Team cards show each member's own 7-day tokens: step usage rows and `GET /usage` attempts now carry `member`, and `GET /team` totals usage per member instead of per profile.
- Made every `goworker` command print its usage line on `-h` or `--help` (exit 0) and with any argument error (exit 2). `goworker status TASK` now lists each review step's `verdict` and `findings` in `reviews`, and the new `goworker diff TASK` prints the latest diff a step of the task stored (exit 3 when there is none).
- Paused a task instead of failing it when a provider CLI is not logged in or its session expired or was revoked (Claude Code, Codex, and Antigravity). The pause has the reason `login_required` and no resume time, keeps the workspace, and ends when you run `goworker resume` after logging in. A step that fails with an unrecognized error now runs the provider's login check once and pauses the same way if the provider is signed out. See [Configuration](docs/CONFIGURATION.md#provider-login-problems).
- Made a manual trigger request with a duplicate data field or invalid JSON record a fixed reason in `trigger_error` instead of the key name or decoder text. The docs now say that `catch_up: skip` and `once` record one skipped event naming only the latest passed-over slot, and that removing a trigger and adding it back drops its pause.
- Recovered a task workspace whose Git worktree registration was left behind by an archived state directory: creating the workspace now drops registrations whose folder is gone and retries once, instead of failing the task at its first step. A registered worktree whose folder exists is never touched.
- Preserve failed task workspace changes as a recoverable patch before cleanup.
- Added `goworker inbox` and `goworker next` (and `GET /inbox`, `Client.Inbox`, and the operator MCP tools `inbox` and `next`): what needs you in order of need (pending approvals, open failures, tasks paused for quota, coordinators that spent their wakes) with the exact commands that resolve each. `approve`, `reject` and `request-changes` now accept a task ID and use its pending approval's current hash, `--hash` accepts a prefix of at least 12 characters, `approve TASK` asks y/N on a terminal, and the MCP `approval_request_changes` accepts `task`.
- Added a hand brake: `goworker pause [--reason TEXT]` and `POST /pause` stop the hub from starting new work (tasks already running finish; submissions still queue), `goworker resume` lifts it, and `GET /hub` reports who paused and why. `goworker cancel TASK --tree` and `POST /tasks/{id}/cancel?tree=true` cancel a task and every non-terminal task it launched. The desktop app gets **Pause all** / **Resume** in the header and cockpit and **Cancel mission**, which lists the affected tasks before it asks to confirm.
- Added coordinator wakes: an agent step with `wake` and a `next` handoff field parks as `waiting` without holding a slot or project reservation, receives its child tasks' results in a mailbox, and runs again with a digest of its children after a batch window, up to `max_wakes` and within the project's `max_parallel`, ahead of the project's queued tasks; open children keep it waiting however long they take, a spent budget keeps it waiting for a person without failing, the desktop can cancel a waiting task, and its Team card shows the member waiting for its subtasks. Schema version 8 requires a fresh state directory.
- Fixed the Team card of the member who worked a task that now waits for your review: it shows "Waiting for your review" instead of "Free", even when the approval step has no member of its own.
- Added a Board view to Work in the desktop app, next to the list: five fixed columns (Queued, Working, Waiting for you, Done, Needs a look) whose counts match the Cockpit, with no dragging. The choice is remembered, and a card opens the task. Tasks without a summary are now named by the first line of their brief, issue, or first text input instead of the workflow name.
- Showed triggers in the desktop app: each workflow card in Flows lists how it starts, by hand and through each trigger with its state, and can pause, resume, or run a fire trigger. Work and task detail show who started a task: you, an agent, a retry, or a trigger. The desktop backend adds `GET /triggers` and `POST /triggers/{id}/pause`, `/resume`, and `/fire`.
- Added an **Audit report** section to task detail in the desktop app. It loads `GET /tasks/{id}/report` when opened and shows totals, checks, repairs, reviews, out-of-scope notes, step results, and the launched tasks, and says when the report was cut to fit.
- Documented building and running the desktop app on Linux (GTK 4 and WebKitGTK 6.0) and set its program name so window managers group its windows.
- Added a `Dockerfile`, `compose.yaml`, and the [Docker guide](docs/DOCKER.md) to run the daemon on Linux in a container as an unprivileged user, with the state and repositories on mounts. The image includes the simulated agent; agent CLIs go in an image built on top of it.
- Made the `touches` path error name the rejected path and say what is accepted (a file or directory path relative to the workspace, without globs, `..` or a leading slash), and documented that a path without a trailing `/` covers that file or the files directly in that directory, while a trailing `/` also covers its subdirectories.
- Showed what each team member does now on its Team card in the desktop app: working on a task and its step, waiting for your review, paused for quota until a time, tasks waiting for it, or free. A click opens the task in Work, and the cards update from the live feed. The desktop team view now includes each member's `max_parallel`, `running`, and `queued`.
- Added `rails` at the top level, per project, and per workflow, with inheritance, built-in protected branches, denied paths, and secret patterns that lower levels only add to (`inherit_defaults: false` drops them and needs `--yes`), ceiling checks at publication, `--yes` only for widenings (`rails/WORKFLOW/PROJECT/FIELD`), and `config validate --json` output of the effective rails. `approvals.timeout` is now an alias of `rails.approval.timeout` and left workflow authority, so changing it no longer fails admitted tasks. Schema version 7 requires a fresh state directory.
- Showed coordinator subtasks in the desktop app: Work nests the tasks a coordinator launched under it with a done count and a fold button, and task detail lists **What it launched** and links a subtask to its parent. The desktop snapshot now includes each task's `source` and `parent_id`.
- Added scheduled and manual workflow triggers with durable pause and resume, catch-up, per-trigger admission limits, and an audit log. Firing, pausing, and resuming a trigger require the operator token. Schema version 6 requires a fresh state directory.
- The desktop app now follows the system "Reduce motion" setting and turns off its slide and fade transitions.
- Required an operator token on every operator request that changes state, such as approving, rejecting, requesting changes, cancelling, marking a task handled, applying configuration, recovering, resuming, and pruning storage. The daemon writes a new token to `STATE_DIR/operator.token` (mode 0600) at each start; the CLI, desktop app, `goworker mcp`, and the Go client send it automatically, nobody handles it by hand, agents never receive it, a client refused right after a daemon restart re-reads it and retries once, and requests without it fail with `401 OPERATOR_TOKEN_REQUIRED` or `401 OPERATOR_TOKEN_INVALID`. Publishing now refuses tool `env` entries that name `GOWORKER_STATE_DIR`; revisions stored earlier still load, and the daemon withholds those entries at run time. See [Security](docs/SECURITY.md).
- Bounded each JSON-RPC message from a brokered MCP server to 4 MiB. A server that sends a longer message, or output with no newline, now fails the call and is stopped instead of growing daemon memory without limit; the next call starts it again.
- Added `goworker handle TASK --note "..."` and `POST /tasks/{id}/handle` to mark a failed, cancelled, or interrupted task handled, exposed `handled` on tasks so clients count only open failures, hid handled tasks from `goworker list` unless `--all`, and ended a rejected approval as the new terminal status `rejected` instead of `failed`.
- Fixed Claude Code usage limits reported as "You've hit your … limit · resets <time> (<zone>)" or with the `usage_limit_reached` API error failing the task; they now pause it for the usage limit and resume at the reported reset.
- Added ordered model fallback and usage-based rotation within an agent profile. The hub audits model choices, waits for the earliest reset when all models are exhausted, and reports model quota in the team and provider APIs. Step usage now records the chosen model. Schema version 4 requires a fresh state directory.
- Added `goworker init --template coordinator` to generate a role-based Codex and Claude Code team with six workflows, including cross-provider review and coordinator task submission.
- Failed an edit step that leaves no workspace changes with `no_changes`, and one still incomplete after its continuations with `incomplete`, before approval, and showed the reason in the desktop feed; the new `allow_empty: true` step field and the starter workflows' simulated agent steps skip the no-changes check.
- Ran agent steps that name a `role` on a team member of that role, with the member's profile. A step runs again on the member that ran it before in the same task, and `cross_provider: true` skips members on the adapter of the task's latest edit step.
- Added per-member queues: a member runs at most `max_parallel` role steps at once, and other tasks wait in submission order while keeping their slot and project reservation. Waiting does not count toward the step timeout, and cancelling removes a waiting task.
- Added `member_queued` and `member_assigned` events, recorded the member name in per-step usage for role steps, and added `max_parallel`, `running`, and `queued` to `GET /team` and LOAD and QUEUED columns to `goworker team`.
- Added a `config validate` and `config apply` warning when `max_slots` or a project's `max_parallel` is below the sum of member limits for role steps.
- Included each role step's team members, profile authority, and `cross_provider` setting in workflow authority. Changes to this authority require confirmation on `config apply` and supersede stale approvals when approval is attempted.
- Added implicit checks on edit-capable agent steps with `check: true`. They use the existing repair flow and appear in approval evidence and desktop task progress.
- Added manifest validation for agent roles, cross-provider review, and per-member `max_parallel`. Required a configured `task.submit` grant on at least one member of every non-empty team.
- Fixed `goworker config apply` and tasks pinned to a revision published before the coordinator rule failing with `REQUIRED at team`; the rule now applies only to new publications.
- Added `workflows` and `max_children` to the `task.submit` hub tool so a granted coordinator profile can launch the listed workflows, each ending with an approval, up to `max_children` tasks (default 3). See [Configuration](docs/CONFIGURATION.md#launching-tasks-from-an-agent).
- Changed agent task submission to require the `task.submit` grant with the requested workflow listed. Agents without the grant can no longer submit tasks through `goworker agent task submit` or `POST /agent/v1/tasks`, which now fail with `403 TOOL_DENIED`.
- Made a repeated identical submission from the same parent task return the existing child with `deduplicated: true` instead of queuing a duplicate.
- Added `source` and `parent_id` to tasks, `children` to `GET /tasks/{id}` and `goworker status ID`, `parent_id` and `deduplicated` to agent submit replies, and `tokens_cached` to per-step usage.
- Returned the daemon's reason when a hub tool call fails, such as reaching the child limit, instead of a generic error.
- Added `goworker mcp`, an operator MCP server that lets an external coordinator submit and follow tasks and request changes, while approving, rejecting and cancelling stay human-only.
- Added `goworker report TASK [--json]`, `GET /tasks/{id}/report` and the `task_report` MCP tool: an audit report of a task and the tasks it launched, with per-step member, wait, duration and tokens, checks and repairs, handoff excerpts, approvals and revisions, out-of-scope notes, and totals for the task tree.
- Added `goworker resubmit` to submit a terminal or quota-paused task under the current configuration.

- Added an optional `revise` field on approval steps that names which earlier editing agent step reruns, with the steps after it, when changes are requested.
- Fixed named approval revisions to resume the implementer's provider conversation when its profile has a positive `max_continues` and the step declares a handoff `output`.
- Skipped automated repairs for confidently out-of-scope failures in direct Go test checks. Wrapper checks can report Go test diagnostics and retain their configured retries.
- Recorded per-invocation prompt sizes and fresh versus cached input telemetry when available.

- Retried empty Antigravity reports once in the same conversation after a denied read and added Git metadata guidance for read-only reviews.
- Fixed Antigravity reviews to continue after a denied read while reporting a warning.
- Added agent-step reading lists and a reference mode for prior evidence in prompts.

- Added typed placeholder handoffs to fake agent reports for dry runs.
- Used the project Git identity and descriptive task metadata for delivery commits.

- Fixed tasks to pause when Codex, Claude Code, or Antigravity reported a usage limit, using the provider’s reset time when available.

- Updated the desktop Home status banner to flag failed and interrupted tasks instead of showing "All good", and separated failed, cancelled, and interrupted tasks into a "Needs a look" group above completed tasks (EN/ES).
- Replaced the CLI wording in desktop permission confirmations with a plain-language list of what changes, and made the Home task list use the full width when no task is selected.
- Added step continuation: an agent step that reports `incomplete` runs again in the same session within the profile's `max_continues`, recorded as `step_continued` events in the feed, `goworker watch` and the desktop timeline (EN/ES).
- Added board IDs to desktop task titles when available.
- Added `GET /providers`: CLI install, sign-in and active quota pause per provider, checked without spending tokens.
- Added a structured `changes` list to `AUTHORITY_CONFIRMATION` errors.
- Added a desktop Workflows tab with starter templates, a visual step-and-input builder, a copyable YAML preview, and two-step first-run onboarding on Home when no configuration is published (EN/ES).
- Added manifest settings for global dispatch slots and per-project reservations, with confirmation for increases and conflict checks for limits below current usage.
- Added `active_tasks` and `max_slots` to `GET /hub`, `goworker status` without arguments for the hub snapshot, and a desktop Home strip that shows every running task with "{used} of {max} running" (EN/ES).

- Added desktop routes to read and publish the configuration.
- Replaced the read-only desktop Team table with editable member cards and a side drawer for adding and editing team members and profiles, including authority confirmation, revision conflict reload, and inline validation errors (EN/ES).
- Reorganized the desktop home into Home, Team and Usage & Settings, with a New task dialog and tasks grouped by what needs attention; task detail now shows step progress, a plain summary in local time, a colored diff, and collapsed technical details.
- Added `fresh_session` to workflows and agent steps so a step starts a fresh provider session.
- Fixed a requested change continuing another profile's provider session.
- Disabled saved conversation memory for Codex and Claude Code steps.

- Removed direct MCP tools from broker discovery so agents use the provider-native server for direct calls.
- Exposed per-step measurement rows in `GET /tasks/{id}` as `steps` (`step`, `step_id`, `profile`, `provider`, `duration_ms`, `tokens_in`, `tokens_out`, `cost_micro_usd`, preserving `null` for unknown values) and added `TaskStep` / `Task.Steps` to the Go client.
- Added the `max_output_bytes` profile key: a step that writes more agent output than allowed fails instead of being truncated.
- Fixed configuration diffs ignoring changes to profile skills and limits.
- Added the `max_turns` profile key (`1` to `500`, part of workflow authority) for `claude` profiles (`--max-turns N`, failing with `turn limit reached (N)` when reached); rejected with `UNSUPPORTED` at `profiles.ID.max_turns` on `codex`, `antigravity`, and `fake`.
- Enforced a default 4 MiB per-step output cap across all adapters in the hub, stopping capture, terminating the process group, and failing the step with `output limit reached (N bytes)` when exceeded.
- Added the informational `team:` manifest section, operator `GET /team` and `goworker team [--json]`, minimal agent `GET /agent/v1/team` and `goworker agent team` (`{name, role, description}` only), and a read-only Team tab in the desktop app (EN/ES).
- `POST /storage/prune` and `goworker storage prune` now also delete ephemeral stream events of terminal tasks (`succeeded`, `failed`, `cancelled`) using the same age and byte-budget limits, run `PRAGMA incremental_vacuum`, record one summary `artifact_pruned` milestone event per prune, and report `events_deleted`.

- Store step log and diff paths in events, evidence, approval subjects, and failure reasons as slash-separated paths relative to the state directory.

- Enforce agent follow-up limits atomically when admitting tasks.

- Batch streamed agent observations at 200 ms intervals.

- Baseline SQLite schema v1 (ADR 0007): `STRICT` tables, integer primary keys formatted as `t_%04d`/`ap_%04d`/`at_%04d` at the boundary, UTC Unix millisecond timestamps, `slots`-based execution leases, `step_usage` rows, ephemeral event classification, `0600` database creation, and `application_id = 0x47574149` / `user_version = 1` with no migrations from older schemas.
- Deliver manifest-defined skills to Codex and Claude Code from revision snapshots.
- Add workflow evaluation against local golden Go repositories.
- Agent steps can declare `output:` with typed `fields` and `max_bytes` (default 16384, at most 65536). The step returns the fields as a final ```json block, the daemon validates them, and later steps that list the step in `from` receive them as a `handoff` object. An invalid or oversized handoff fails the step. See [Typed handoffs](docs/CONFIGURATION.md#typed-handoffs).

- Clear stale quota resume times and provider sessions when tasks leave their applicable states, and record artifact pruning after file removal.

- Added `goworker agent` (including `help`, `tools`, `describe`, `call`, `task submit/status`, `note`, and `mcp`) backed by per-attempt bearer tokens and `/agent/v1/` routes, wired `kind: hub` tools, and isolated operator routes from agent tokens with `403 FORBIDDEN_AGENT`. See [Agent CLI](docs/AGENT_CLI.md).
- Added recovery inspection and discard, keep, and retry actions for interrupted tasks. Resume now requires reconciliation unless `--force` is supplied.

- A task waiting for approval no longer holds the execution slot. Tasks on other projects run while it waits, and a project has at most one unfinished task, so later tasks for it stay queued. Approvals still expire and paused tasks still resume while another task runs.
- Reviewers can request changes at an approval. `goworker request-changes ID --hash HASH --feedback TEXT` (or `--feedback-file`) and `POST /approvals/{id}` with `decision: request_changes` run the reviewed agent step again with the feedback and open a new approval. Approval steps accept `max_revisions` (1 to 5, default 2). The desktop app labels the new `changes_requested` state.
- Profiles can grant direct MCP servers to Codex and Claude Code, bypassing broker checks.
- Added a macOS Antigravity adapter with sandboxed workspace access and quota reporting.

- Approving after workspace evidence changes now supersedes the pending approval and reports stale evidence.

- A provider usage limit now pauses a task as `paused_quota` instead of failing it. The task frees the slot, queues again at the provider's resume time (15 minutes if unknown), and ends `failed` with `policy_changed` if its authority changed meanwhile.
- Added `goworker usage [--days N]` and `GET /usage`. They report what each attempt consumed (tokens, duration, cost) and per-day totals. Figures an adapter did not report stay unknown (`null`) and are counted separately instead of as zero.
- Added `goworker storage stats`, `goworker storage prune [--older-than DURATION] [--max-bytes N] [--dry-run]`, `GET /storage`, and `POST /storage/prune` to report and prune eligible terminal-task artifact files while recording `artifact_pruned` audit events with SHA-256 digests.
- Manifests can record tool definitions and profile grants; changes to them alter workflow authority. The daemon prepares a broker for script and MCP tools, with audited calls; an agent-facing interface is not yet available.

- The desktop app is now in English by default and has an EN | ES switch in the header that changes the whole interface without a reload. The choice is remembered, and dates and numbers follow it. Agent output, diffs, and check output are shown as written.
- Manifests accept an optional top-level `language` (`en` or `es`, default `en`). Agent prompts ask for replies in that language. `goworker init` writes a commented `language` line.
- The desktop app now loads cleanly before a configuration is published (`404 NOT_FOUND` on `/config`) and caches parsed workflow forms per immutable revision.
- `GET /events` now rejects unknown or repeated query parameters with `INVALID_REQUEST`. Offline CLI commands (`init`, `config validate`, and `doctor FILE`) no longer require a resolvable default state directory.
- Workflows can set `max_fix_attempts` to retry a failed project check with a new turn informed by the check output. Approvals include the attempts in execution order.
- The desktop app now submits work from workflow forms, streams the transcript, shows approval diffs and check results, and copies the checkout command for delivered branches.
- Added a resumable audit feed and a hub status endpoint. `goworker watch` now streams task events and live output as JSON lines.
- Profiles now set `access` (`read_only`, `edit`, or `edit_and_run`; default `read_only`) and `network` (default `false`) instead of `native.shell`, and each adapter maps them to its own CLI controls or rejects the pair it cannot enforce. A manifest that still sets `native.shell` fails validation, so publishing an existing manifest needs the new fields. The authority hash changed, so `config apply` asks for confirmation once for workflows that run agent steps. `doctor` prints each profile's access, network, and flags.
- The Claude Code adapter now supports `edit` and `edit_and_run` (inside Claude Code's command sandbox) and confines its file tools to the workspace.
- Added a Claude Code adapter (`adapter: claude`). `doctor` reports its version and sign-in state. Its tests replay recorded Claude Code runs.
- Completed workflows with changes leave a local `goworker/<task_id>` branch. `status` and `watch` show the delivered branch and commit.
- Added `goworker service` to install, inspect, and remove the background daemon on macOS and Linux.
- Added the local `goworker` daemon and CLI, with a durable FIFO queue and one active task at a time.
- Added a public Go client for the daemon's Unix socket. The CLI shares that implementation.
- Added a macOS desktop app that shows the task queue, event timeline, approval evidence, and hub state from the running daemon.
- Added operator actions (`approve`, `reject` with required reason, `cancel`, and `resume`) to the desktop app, keeping the full approval `subject_hash` visible and mapping API error codes to plain-word messages.
- Added strict YAML and JSON configuration, immutable revisions, and confirmation before publishing changes to execution authority.
- Added approval gates bound to the reviewed workspace evidence, plus task inspection, cancellation, and recovery.
- Added a no-credentials fake agent and a Codex CLI adapter. Its tests replay recorded Codex failure runs; a successful end-to-end Codex run is still pending.
- The Codex adapter now reports commands as tool calls and results, and token usage (input, cached, output, reasoning; no cost). Transient reconnect errors no longer fail a run that completes.
- `doctor` prints a Codex `auth` state (`authenticated`, `not authenticated`, or `unknown`) using `codex login status`.
- Fixed Codex workspace-mode selection and executable lookup in `doctor`.
- Building from source now requires Go 1.27 or later.
- Removed the legacy v1 application and its dependencies from `develop`. v1 remains in the `master` branch history.
- Added `goworker init`, which writes a starter manifest for the current Git repository with `fix-issue`, `write-tests`, and `review-only` workflows. Example workflows are in `examples/`.
- Added `config apply --expect current`, which keeps compare-and-set: a publish between the read and the write fails with `REVISION_CONFLICT`. `approvals show` prints the exact `approve` and `reject` commands on stderr, including `--state-dir` when you passed it.
- `goworker init --force` replaces the manifest atomically and refuses to overwrite a symbolic link or a non-regular file. `init` reports a missing directory separately from a directory outside Git, and includes Git's own message.
- Workspace evidence now enforces its 4 MiB capture limit. A larger diff fails the task instead of being stored in full.
- Git worktree commands and repository hooks now run with the allowlisted environment and are stopped as a process group, so hooks never see the daemon's other environment variables.
- Error messages from agent runs now start with the adapter name (`codex:`, `command:`) instead of `runner:`.
- Install docs now cover building from a `develop` checkout and `go install …@develop`; `@latest` works after the first tagged release. Release archives will be published for macOS and Linux (amd64 and arm64) with checksums.
