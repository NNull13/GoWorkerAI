# Control socket API

The current HTTP contract between the daemon and local operator clients.

Go programs can use the [typed socket client](../client/README.md). The CLI uses the same client.

- **Transport:** HTTP/1.1 over the Unix socket `STATE_DIR/hub.sock`, mode 0600. Clients use `http://local`.
- **Trust:** only the local operator, the user who owns the state directory, can connect.
- **Operator token:** at every start the daemon writes a new random token to `STATE_DIR/operator.token` (mode 0600) and removes it on shutdown. The rules apply to every endpoint below outside `/agent/v1/`, as the **Token** column shows, and are checked on the route the router matched, however the path is encoded:
  - Every request, reads included, needs exactly one `Authorization: Bearer <token>` header with the current token, or with a live [scoped token](SECURITY.md#scoped-tokens) where the **Token** column says `operate`. A scoped token anywhere else fails with `403 PERSON_REQUIRED`. Without an `Authorization` header it fails with `401 OPERATOR_TOKEN_REQUIRED`.
  - Any other `Authorization` value, on any of these routes, fails with `401 OPERATOR_TOKEN_INVALID`: a wrong or earlier token, an expired or revoked scoped token, another scheme, or more than one header. A live agent token fails with `403 FORBIDDEN_AGENT` instead.
  - A path or method that matches no endpoint gets the router's plain `404` or `405` before any token check.

  The CLI, the desktop app, `goworker mcp`, and the [Go client](../client/README.md) read the file on each request. The CLI and `goworker mcp` read the file named by `GOWORKER_OPERATOR_TOKEN_FILE` instead when it is set. Agent routes under `/agent/v1/` use per-attempt agent tokens instead. See [Security](SECURITY.md) for what this protects against.
- **Encoding:** JSON request and response bodies on the endpoints below. Unknown request fields are rejected. A list is always in a named field of an object, such as `{"approvals":[...]}`.

## Stability

Within v2, endpoints, fields, error codes, and CLI exit codes are only added, never removed, renamed, or given another meaning. The same holds for the JSON that the CLI prints. Ignore the fields, event kinds, and values that you do not know: new ones can appear in any release. Tables and other text for people can change at any time, and so can the text of `message` and `reason`.

## Errors

Errors returned by the endpoint handlers have `code` and `message` fields. An unmatched path or unsupported method can receive a plain HTTP error from the router.

```json
{"code": "REVISION_CONFLICT", "message": "human-readable detail"}
```

| Code | HTTP | CLI exit code | Meaning |
| --- | --- | --- | --- |
| `CONFIG_INVALID` | 400 | 2 | The configuration snapshot failed validation. |
| `EXPECT_REQUIRED` | 400 | 2 | Publication omitted the expected revision. |
| `INVALID_REQUEST` | 400 | 2 | Invalid query parameters or a request body that could not be decoded, has unknown fields, or exceeds the endpoint limit. |
| `INPUT_INVALID` | 400 | 2 | Invalid workflow, project, key length, or input object. |
| `NO_ACTIVE_CONFIG` | 400 | 2 | New admission requires a published configuration. |
| `REASON_REQUIRED` | 400 | 2 | Rejecting an approval, or approving a change that the rails block, requires a nonblank reason. |
| `FEEDBACK_INVALID` | 400 | 2 | Requesting changes needs nonblank feedback of at most 8 KiB. |
| `NOTE_INVALID` | 400 | 2 | Marking a task handled needs a nonblank note of at most 500 bytes. |
| `NOT_FOUND` | 404 | 3 | The task, approval, trigger, or configuration is missing. |
| `REVISION_CONFLICT` | 409 | 4 | The expected revision differs from the active revision. |
| `AUTHORITY_CONFIRMATION` | 409 | 4 | The new configuration changes execution authority and requires confirmation; the response includes a `changes` array of affected authority entries and, when the publication would hold unfinished tasks for a repin, a `stops` array of their IDs. |
| `TRIGGER_PAUSED` | 409 | 4 | The trigger is paused. |
| `AUTONOMY_PAUSED` | 409 | 4 | Autonomy is paused, so a manual trigger request or a task submitted by an agent is refused. Send it again after the resume. |
| `RAIL_BLOCKED` | 409 | 4 | The rails refuse to admit the task ([admission rails](CONFIGURATION.md#admission-rails)) or protect the target of a delivery that does not [confirm it](#deliver). |
| `DELIVERY_FAILED` | 409 | 4 | The work could not go into the branch, which was left as it was. The message says why. |
| `TRIGGER_LIMIT` | 429 | 4 | A trigger admission limit was reached. Retry the same request ID later. |
| `IDEMPOTENCY_CONFLICT` | 409 | 4 | The key already belongs to a different request. |
| `EVIDENCE_CHANGED` | 409 | 4 | The approval hash or workspace evidence no longer matches. A changed workspace supersedes the pending approval. |
| `POLICY_CHANGED` | 409 | 4 | The authority of the approval step itself changed and the approval was superseded. |
| `REVISION_LIMIT` | 409 | 4 | The approval has used all its revisions. It stays pending and can still be approved or rejected. |
| `CONFLICT` | 409 | 4 | A revision changed during admission or a transition conflicts with stored state. |
| `UNAUTHORIZED` | 401 | 6 | Missing, malformed, unknown, or revoked agent bearer token on `/agent/v1/`. |
| `OPERATOR_TOKEN_REQUIRED` | 401 | 6 | An operator request arrived without credentials. |
| `OPERATOR_TOKEN_INVALID` | 401 | 6 | An operator request carried credentials that are neither the current operator token nor a live scoped token, such as a token from an earlier daemon start or a revoked one. |
| `PERSON_REQUIRED` | 403 | 6 | The scoped token may not do this: a person must, with the operator token. |
| `FORBIDDEN_AGENT` | 403 | 6 | A live agent bearer token sent to an operator route. |
| `TOOL_DENIED` | 403 | 6 | Tool is not granted to the caller's profile or requires approval, or the profile may not submit the requested workflow. |
| `TOOL_INVALID_INPUT` | 400 | 2 | Tool input failed schema validation. |
| `TOOL_NOT_FOUND` | 404 | 3 | Tool is unknown or not granted to the caller's profile. |
| `TOOL_TIMEOUT` | 504 | 1 | Tool execution timed out. |
| `INTERNAL` | 500 | 1 | Unexpected server error. |

## Task list

`GET /tasks?limit=N&before=TASK` returns `{"tasks":[...],"next":"t_0042"}`. `tasks` holds every unfinished task (any status other than `succeeded`, `failed`, `cancelled`, `interrupted`, and `rejected`) and the newest `limit` finished ones, in ascending `seq` order. Both query parameters are optional, and unknown or repeated ones return `INVALID_REQUEST`. `limit` defaults to 200 and is capped at 1000. `before` is a task ID: only finished tasks older than it are returned. `next` is the oldest finished task in `tasks`, and is present only when older finished tasks remain; pass it as `before` to read the next page. Unfinished tasks are in every page. A malformed `before` returns `NOT_FOUND`.

To keep the list small, a listed task's `inputs` holds only what a list shows, each text clipped to 256 bytes with a trailing `…`: `board_id` and `summary` when they are non-blank text, and the first non-blank line of the main text input under its own name (the first of `brief`, `issue`, `title`, `goal`, `prompt` and `request` that is text, then any other text input in name order). `GET /tasks/{id}` returns the full `inputs`; read it before resubmitting a task. A listed failed or interrupted task has `superseded: true` when a newer task, anywhere in the history, has the same workflow, project, parent, base task and inputs, as a resubmission leaves them. `GET /tasks/{id}` and `POST /tasks` never set `superseded`. A listed task whose work was delivered into another branch has its `integration`, so a commit there leads back to its task.

## Resources

```text
Task      {id, seq, revision, workflow, project, inputs, status, step, attempt_id?, reason?, resume_at?, delivery?, steps?, deduplicated, source?, parent_id?, base_task?, children?, integration?, handled, handled_at?, handled_note?, superseded?}
Approval  {id, task_id, attempt_id, step, hash, subject, state, expires_at, revisions?, max_revisions?, feedback?}
Revision  {id, data}
Event     {seq, task_id, kind, step, data, at}
```


Task `status`: `queued`, `running`, `cancelling`, `awaiting_approval`, `ready`, `succeeded`, `failed`, `rejected`, `cancelled`, `interrupted`, `paused`, `waiting`. `rejected` is terminal and means the operator rejected the task's approval; an expired approval still ends the task as `failed`. A `waiting` task is a coordinator parked until its child tasks report; it holds no slot and no project reservation. A `paused` task keeps its workspace and step and does not hold the active slot. Its `reason` says what resumes it: `provider_limit` or `retry_window` (a usage limit; `resume_at`, UTC RFC 3339, says when the daemon queues it again), `login_required` (log in to the provider, then `goworker resume`), or `config_changed` (`goworker repin TASK`; see [Repin](#repin)). Only the first two have a `resume_at`. Approval `state`: `pending`, `approved`, `rejected`, `expired`, `cancelled`, `superseded`, `changes_requested`. `revisions` counts the revisions requested at the same gate before this approval, `max_revisions` is the gate's limit, and `feedback` holds the reviewer's request once the state is `changes_requested`. `revisions` is omitted when zero.

The approval `hash` is the SHA-256 digest of the serialized `subject` object. The subject covers these fields.

- `policy_revision` is the digest of the selected project's checkout and check command, the approval timeout, the ordered workflow step IDs, types, profile references and evidence references, fix attempt and revision limits, and the referenced profiles' adapters, executable bindings, access and network settings, and isolation modes.
- `snapshot` is the digest of the workspace base commit and captured diff at the gate.
- `evidence` is the ordered list of reviewed steps. Each entry contains `step`, its `snapshot`, the state-relative diff path in `report`, the state-relative log path in `log` (slash-separated, such as `artifacts/t_0001/implement.log`), and an optional bounded `output` excerpt.

Task `delivery`, when present, contains `branch` and the full `commit` ID recorded when the branch was created. The branch is gone once the work was delivered into another one, unless it was kept.

Task `integration`, in `GET /tasks/{id}` and, once `delivered`, in `GET /tasks`, says where the work of a succeeded task stands on its way into a branch: `state` (`pending`, `running`, `delivered`, or `failed`), `into`, `protected`, `untested`, `method`, `commit`, `actor` (an [actor](#actors) of kind `operator` or `auto`), `keep_branch`, `reason`, `conflicts`, `log` (the check's log), and `at`. While `pending`, `into` is the branch a delivery uses by default, and is omitted when there is none. `protected` is true when `into` is a protected branch: a delivery then needs `confirm_protected`, and a `delivered` one had it. `untested` is true when, in addition, the project has no check, so nothing tested the work.

A task in `failed`, `cancelled`, or `interrupted` can be marked handled. Every task carries `handled` (`false` until then); a handled task also carries `handled_at` (UTC RFC 3339) and `handled_note`. Clients count only unhandled tasks of those statuses as open failures.

Task `source` says who admitted the task: `operator`, `token/<name>` (submitted with a [scoped token](SECURITY.md#scoped-tokens)), `agent` (launched by an agent step with `task.submit`), `recovery` (a retried interrupted task), or `trigger/<id>` (a configured trigger). `parent_id` names the task that launched it, or the interrupted task it retries, and is omitted for operator submissions.

`GET /tasks/{id}` also returns `steps` when agent step usage has been recorded. Each entry is `{step, step_id, member, profile, provider, duration_ms, tokens_in, tokens_out, tokens_cached, cost_micro_usd}` in execution order (`attempt_no`, then `seq`). `tokens_cached` counts input tokens served from the provider's cache. Unknown token counts and costs stay `null`, not `0`. It also returns `children`, the IDs of the tasks this task launched, oldest first, when there are any. `GET /tasks` and `POST /tasks` omit `steps` and `children`.

Revision `data` is the normalized manifest as base64-encoded JSON bytes. Event `data` is a JSON object whose fields depend on the event `kind`. Step completion events can include a bounded output excerpt and paths to the log and diff.

Event `seq` is a global sequence number. `task_id` is a string for task events and `null` for hub events. `step` is the zero-based workflow step index and is zero for hub events. `at` is a UTC RFC 3339 timestamp.

### Actors

Event `data` has an `actor` object, `{kind, name?}`, when someone asked for what the event records:

| `kind` | `name` | Who |
| --- | --- | --- |
| `operator` | none | A request with the operator token: the CLI or the desktop app. |
| `token` | the token's name | A request with a scoped token. |
| `agent` | the task ID | An agent step, through `/agent/v1/`. |
| `auto` | none | The daemon, by the configured approval policy or `rails.git.integrate`. |

An event without `actor` is the daemon moving its own work along, or was recorded before actors existed. `mailbox` events never have one. In a task report, each entry of `approvals` has `decided_by`, the actor who ended the approval.

## Endpoints

In the **Token** column, `Required` is the operator token and `operate` also accepts a [scoped token](SECURITY.md#scoped-tokens).

| Method and path | Purpose | Token |
| --- | --- | --- |
| `GET /config` | Active revision. 404 when none. | `operate` |
| `POST /config` | Publish `{expected, config, confirm?}`. Use `"none"` for the first revision and send a self-contained normalized manifest as the `config` object. Body limit 2 MiB. | Required |
| `GET /events` | Read the durable audit feed, optionally filtered by task and long-polled. | `operate` |
| `GET /hub` | Read the hub's dispatch state and active revision. | `operate` |
| `GET /whoami` | The `{actor, scope, expires_at?}` of the token the request carries; `scope` is `all` or `operate`. | Any |
| `GET /tokens` | `{tokens}`, every scoped token as `{name, scope, state, created_at, expires_at, revoked_at?}`; `state` is `active`, `expired`, or `revoked`. | `operate` |
| `POST /tokens` | Create a scoped token with `{name, expires_in?}`, a Go duration (default `720h`). Returns it with `path`, the file that holds the secret. A name already used returns `CONFLICT`. Body limit 4 KiB. | Required |
| `POST /tokens/{name}/revoke` | Revoke a scoped token and delete its file. Repeating it succeeds. | Required |
| `GET /triggers` | `{triggers}`, the active ones with their state and recent audit events. See [Triggers](#triggers). | `operate` |
| `POST /triggers/{id}/fire` | Admit a manual event with `{request_id, data?}`. Body limit 128 KiB. | `operate` |
| `POST /triggers/{id}/pause` | Pause a trigger. | Required |
| `POST /triggers/{id}/resume` | Resume a trigger. | Required |
| `GET /tasks` | Every unfinished task and a page of the newest finished ones, in `seq` order, as `{tasks, next?}` with clipped `inputs`. See [Task list](#task-list). Query `limit`, `before`. | `operate` |
| `POST /tasks` | Submit `{workflow, project, inputs?, key?, base_task?}`. Omitted inputs default to an empty object. `base_task` is the ID of the task to [build on](CONFIGURATION.md#building-on-another-task); one that cannot be built on returns `INPUT_INVALID` with the reason. Replies after commit. Body limit 128 KiB. | `operate` |
| `GET /tasks/{id}` | One task with per-step usage rows in `steps` when recorded, the tasks it launched in `children`, and `integration` when it left work to deliver. | `operate` |
| `GET /tasks/{id}/events` | `{events}`, every event of one task, in order. | `operate` |
| `GET /tasks/{id}/diff` | The latest diff a step of the task stored, or with `?snapshot=DIGEST` the one an approval or step names. See [Stored diffs](#stored-diffs). Query `snapshot`. | `operate` |
| `GET /tasks/{id}/logs` | The logs of a task, or with `?step=ID` the end of one. See [Task logs](#task-logs). Query `step`, `round`, `repair`, `tail`. | `operate` |
| `GET /tasks/{id}/report` | Audit report of the task and the tasks it launched. See [Task report](#task-report). | `operate` |
| `POST /tasks/{id}/cancel` | Request cancellation. `?tree=true` also cancels every non-terminal task below it (`parent_id`) and answers `{"accepted":true,"cancelled":[...]}` with the IDs it asked to stop, the task first. See [Pause and cancel mission](#pause-and-cancel-mission). A scoped token can only cancel a task it submitted, without `tree`. | `operate` |
| `POST /tasks/{id}/handle` | Mark a failed, cancelled, or interrupted task handled, or dismiss the failed delivery of a succeeded one. | `operate` |
| `POST /tasks/{id}/deliver` | Deliver the work of a succeeded task into a local branch with `{into?, method?, keep_branch?, dry_run?, confirm_protected?}`. Body limit 4 KiB. See [Deliver](#deliver). | Required |
| `POST /tasks/{id}/repin` | Move a task held for a repin to the active configuration and queue it again. See [Repin](#repin). | `operate` |
| `GET /tasks/{id}/recovery` | Inspect an interrupted task and its recovery choices. | `operate` |
| `POST /tasks/{id}/recovery/{action}` | Reconcile with `discard`, `keep`, or `retry`. | Required |
| `GET /inbox` | What needs the operator: `{items}` with pending approvals first, then open `failed` or `interrupted` tasks that are not handled, and interrupted tasks that hold their project even if handled, then succeeded tasks whose last delivery failed, then `paused` tasks (those without `resume_at` first, then by `resume_at`), then coordinators that used every wake. A paused autonomy comes before all of them as an item of kind `autonomy_paused` with no task, the pause reason as `reason`, and the action `goworker autonomy resume`. A task paused on a spent budget is listed with the paused tasks as kind `budget`, with `resume_at` and no `reason`. Each item has `kind` (`approval`, `failure`, `delivery`, `paused`, `budget`, `coordinator`, `autonomy_paused`), `task_id`, `workflow`, `project`, `summary`, `status`, `reason`, and `next_actions`, the exact `goworker` commands that resolve it. A failure item that holds its project names it in `holds`, with the `goworker recover show`, `retry`, `keep` and `discard` actions. An approval item adds `approval_id`, `hash`, `step`, `step_id`, `member`, `revisions` and `max_revisions`, and `verdict`, `findings`, and `risk` as on an approval; an approval whose change the rails block has the `reason` `rail_blocked` and the action `goworker approve TASK --reason "..."`; a paused item's `reason` is the pause reason and its `next_actions` are `goworker repin TASK` and `goworker cancel TASK` for `config_changed`, `goworker resume` for `login_required`, and `goworker resubmit TASK --cancel` for a usage limit, which also adds `resume_at`. | `operate` |
| `GET /approvals` | `{approvals}`, the pending ones. Each has `verdict` and `findings` when one of its reviewed steps returned a typed handoff with a string `verdict` field: the last such handoff's verdict and its `findings` field, or `summary` when `findings` is empty, cut at 2 KiB. Each has `risk` when the risk gate assessed it: `policy`, `outcome` (`human`, or the automatic decision the hub could not complete), `blocked` when a rail blocks the change, `reasons`, the facts and rules that need a person, and `codes`, one stable code per reason in the same order: `rail_blocked`, `rails_require`, `judge_needs_human`, `judge_verdict`, `policy_always`, `elevated_risk`, `check_not_passed`, `unconfined`, or `autonomy_paused`. | `operate` |
| `GET /approvals/{id}` | One approval with its subject, and `verdict` and `findings` as in `GET /approvals`. | `operate` |
| `POST /approvals/{id}` | Decide with `{decision, hash, reason?, feedback?}`. `decision` is `approve`, `reject`, or `request_changes`, and a body without it fails with `INVALID_REQUEST`. Send the full subject hash for every decision, a reason when rejecting, and feedback when requesting changes. `feedback` is only valid with `request_changes`. Body limit 32 KiB, so feedback with many characters that JSON escapes can be refused before the 8 KiB feedback limit applies. A scoped token can only request changes. | `operate` |
| `GET /usage` | Per-attempt usage and per-day totals. See [Usage](#usage). | `operate` |
| `GET /team` | Team roster sorted by name with profile, adapter, model, models, model strategy, model state, access, network, tools, MCP server names (never env or args), skills, 7-day usage of that member (`null` when unknown), and load: `max_parallel`, `running` (task IDs holding a place on the member), and `queued` (task IDs waiting, in service order; a task that may run on any member of its role is listed under each of them). | `operate` |
| `GET /providers` | Provider installation, connection, and quota state; `?refresh=1` rechecks connections. See [Provider connections](#provider-connections). | `operate` |
| `GET /storage` | Artifact disk usage totals (eligible vs. protected). See [Storage retention](#storage-retention). | `operate` |
| `POST /storage/prune` | Prune eligible artifact files by age and/or byte budget. Body limit 4 KiB. See [Storage retention](#storage-retention). | Required |
| `POST /shutdown` | Stop the daemon as `SIGTERM` does: it answers `{"accepted":true}`, then the processes of running tasks end, those tasks become `ready` at the same step for the next daemon, and the socket closes. Refused for agents and scoped tokens. `goworker stop` calls it. | Required |
| `POST /pause` | Stop dispatching new work until resume; optional `?reason=` (at most 200 bytes). Answers `{"paused":true}`. See [Pause and cancel mission](#pause-and-cancel-mission). | Required |
| `POST /resume` | Unpause after reconciliation; `?force=true` overrides unresolved interruptions. | Required |
| `POST /autonomy/pause` | Stop automatic approvals, coordinator wakes, and trigger admissions; optional `?reason=` (at most 200 bytes). Answers `{"paused":true}`. See [Autonomy pause](CONFIGURATION.md#autonomy-pause). | Required |
| `POST /autonomy/resume` | Allow them again. Answers `{"paused":false}`. | Required |
| `GET /agent/v1/help` | Agent profile, granted tools summary, and available commands. Requires `Authorization: Bearer`. | Agent token |
| `GET /agent/v1/tools?query=` | Granted tools for the calling agent profile. | Agent token |
| `GET /agent/v1/tools/{name}` | Tool description and input schema (404 if not granted). | Agent token |
| `POST /agent/v1/tools/{name}/call` | Call a granted tool through the broker under the session's task and profile. | Agent token |
| `POST /agent/v1/tasks` | Submit `{workflow, inputs?, base_task?}` as a child task in the same project. `base_task` must be a task of the same mission. The calling profile needs the `task.submit` grant with the workflow listed in its definition (`TOOL_DENIED` otherwise). Replies `{id, workflow, project, status, step, source: agent/<task_id>, parent_id, deduplicated?}`. An identical repeated call returns the existing child with `deduplicated: true`. A new child beyond the definition's `max_children` (default 3) fails with `CONFLICT`. | Agent token |
| `GET /agent/v1/tasks/{id}` | Status of the calling task or the children it launched (404 otherwise). | Agent token |
| `POST /agent/v1/notes` | Append `{text}` (max 4 KiB) as an `agent_note` event on the calling task. | Agent token |
| `GET /agent/v1/team` | List team members with only `{name, role, description}`. Never exposes profiles, tools, MCP servers, skills, models, or usage. | Agent token |

### Recovery

`GET /tasks/{id}/recovery` returns `workspace` when the retained workspace exists, `has_changes` (whether its files differ from the commit it started from; null if there is no workspace or Git cannot inspect it), optional `changes_error`, `process_group`, the last 20 `events`, available `actions`, and `reconciled`. The process-group state is `unknown`: the store does not record proof that a process group is gone. Inspect possible orphan processes before acting.

### Repin

Before each step, and before each continuation, fix attempt, and model fallback within a step, the executor compares that step's authority in the task's revision with the active revision: the project root (and the check command for a check step), the step's own settings, its profile or the members its role had in the task's revision, and the tool definitions those profiles are granted. Changes elsewhere, such as a new workflow, a new profile, or a member added to the role, leave the task running. When the step's authority differs, the attempt ends and the task becomes `paused` with the reason `config_changed`; the daemon log names the step. It keeps its workspace, completed steps, provider session, and project reservation. Approving a gate checks only the gate step, because every later step is checked when it runs.

`POST /tasks/{id}/repin` takes no body and answers with the task, now `ready` on the active revision at the same step. It records a `repinned` event whose `data` holds `from` and `to` revision IDs, then a `ready` event with the reason `repinned`. It fails with `409 CONFLICT` when the task is not held for a repin, when the active configuration no longer runs the workflow on the project, when the workflow's steps before the task's step changed IDs or order, or when the task's inputs no longer validate. Cancel also works on a held task.

`POST /tasks/{id}/handle` takes `{"note":"..."}` and answers `{"accepted":true}`. It records a `handled` event whose `data` holds `note`. For a succeeded task whose last delivery failed, it only takes the failure out of the inbox. It fails with `409 CONFLICT` for any other task. Handling a handled task again replaces the note and records another event. Agent tokens get `403 FORBIDDEN_AGENT`. Handling changes no task status and does not release a dispatch pause.

`POST /tasks/{id}/recovery/discard` removes the workspace. `keep` creates `goworker/<task_id>-recovered`, or the next free name, at a new commit of its current contents using the project Git identity, then removes the workspace. `retry` queues a new task with the original workflow, project, inputs, and revision, and records `source: recovery/<task_id>` on its queued event. The response is `{"accepted":true}` with `task_id` for a retry and `branch` and `commit` for keep. Each action is available only once, on an interrupted task, and records `recovery_discarded`, `recovery_kept` (with `branch` and `commit`), or `recovery_retried` (with `task_id`), followed by `reconciled` and, unless the task was already handled, `handled`.

`POST /resume` returns a conflict naming the unresolved task and commands until every interruption that paused dispatch is reconciled. `POST /resume?force=true` overrides that check and records `resume_forced`. Neither releases a held project: the answer lists the projects still held in `held`, as on `GET /hub`.

### Deliver

`POST /tasks/{id}/deliver` follows the rules of [delivery into a branch](CONFIGURATION.md#delivery-into-a-branch) and answers with the task's `integration`. `method` is `merge` or `squash`. The request stays open while the project check runs, so give it no short timeout; closing it stops the delivery if the branch has not moved yet. It fails with `409 CONFLICT` when the task has no work to deliver or was delivered into another branch, `400 INPUT_INVALID` for a branch that does not exist or when no target is known, `409 RAIL_BLOCKED` for a protected branch that is not confirmed, and `409 DELIVERY_FAILED` when the merge, the check, or the move fails. Only a `DELIVERY_FAILED` that is not a dry run is recorded.

A protected target needs `confirm_protected` with the exact name of the target branch, such as `{"into":"main","confirm_protected":"main"}`. Send it only after a person confirmed that branch by name. Without it, or with another name, the answer is `RAIL_BLOCKED` and its message says how to confirm. A dry run needs no confirmation and answers with `protected` and `untested`, so a client can ask with the right words. A `confirm_protected` that names anything but the target of an unprotected delivery is `400 INPUT_INVALID`.

A delivery records `delivery_started`, `delivered`, and `delivery_failed` events whose `data` has the fields of `integration` except `state` and `at`, at most 4 KiB; `protected: true` in `delivered` records that a person confirmed a protected branch; conflicts beyond that are left out. `workspace_created` records the `branch` a task workspace started from.

### Event feed

`GET /events?after=SEQ&limit=N&wait=DURATION&task=ID` returns events with `seq > after` in ascending order. All query parameters are optional. Unknown or repeated query parameters return `INVALID_REQUEST`.

| Parameter | Meaning |
| --- | --- |
| `after` | Nonnegative sequence cursor. Defaults to 0. |
| `limit` | Positive maximum number of events to return. Defaults to 200 and is capped at 1000. The page may be shorter to keep its JSON response within 8 MiB. |
| `wait` | Nonnegative Go duration such as `30s`. Defaults to zero and is capped at 60 seconds. If no events match, the server waits for a matching commit or the timeout. |
| `task` | Task ID to filter by. An unknown task returns 404. Omit it to include events for all tasks and the hub. |

```json
{"events":[],"next":42}
```

Each item in `events` has the Event shape above. `next` is the last returned `seq`, or the requested `after` when the list is empty. Save the cursor after handling the page and pass it as `after` to continue after a disconnect or daemon restart. Keep the same task filter when resuming a filtered feed.

Approval decisions record `approval_approved`, `approval_rejected`, `approval_expired`, `approval_cancelled`, `approval_superseded`, and `approval_changes_requested`. The last has `data` with `approval_id`, `subject_hash`, `revision` (the number of this request at the gate), and `feedback_length`. The feedback text is stored with the approval and returned by `GET /approvals/{id}`, never in the event.

A `check_passed` and a `check_failed` observation both include `duration_ms`, the run time of the check command plus `check.lint` when it ran, and `queued_ms`, the time the check waited for a free check slot, omitted when it did not wait. A `check_failed` observation also includes the failed check evidence, whose `output` holds at most 4 KiB: the end of the output and, when the output is longer and the part left out has lines that report a failure, up to 2 KiB of those lines first under `Lines that report a failure:`, with the end under `End of the output:`; `exit_code`, and `scope_result` (`in_scope`, `out_of_scope`, or `unknown`). It may include `failures`, a sorted array of objects with `package` and `tests`. The diagnostics are capped at 32 packages, 64 distinct package/test pairs, and 8 KiB of JSON. Diagnostics require a complete, unambiguous log within those bounds. The result stays `unknown` when retries are disabled (`max_fix_attempts: 0`) or exhausted. An `out_of_scope` result ends the task with `check_failed_out_of_scope` and the state-relative check log. The task stays at the failed check and emits no `fix_attempt_started` for that failure. These diagnostics belong to the observation and are excluded from approval evidence. A failure of the `check.lint` command is always `in_scope` and has no `failures`. The configured `check.format` and `check.lint` are part of project and workflow authority.

The risk gate records `approval_auto` with `data` fields `approval_id`, `policy`, `outcome` (`approve` or `request_changes`), `facts` (strings such as `block secrets: private key in a.go`), and `judge` (`verdict`, `needs_human`, `risk_reasons`), at most 4 KiB. A person approving a blocked change records `approval_forced` with `approval_id`, `policy`, `outcome`, `facts`, and `reason`. See [risk-based approval](CONFIGURATION.md#risk-based-approval).

A step with `rework` that sends the work back records `review_revise` with `data` fields `step` and `target` (step IDs), `round` (one-based), `max_rounds`, `verdict`, and `findings` (at most 600 bytes). Its event `step` is the reviewing step's index. See [review rounds](CONFIGURATION.md#review-rounds).

A continued agent step records `step_continued` with `data` fields `step` (step ID), `profile`, `provider`, `ordinal` (one-based count of continuations of that step), `fix_attempt` (0 outside a check fix), and `previous_log` (state-relative path of the invocation that ended unfinished). Its event `step` is the workflow step index. The event carries no session ID or prompt, and `goworker watch` prints it like any other event. A task whose step stays incomplete after the profile's `max_continues` fails with the reason `incomplete`; one whose provider session is missing or changed fails with `continuation_session_unavailable`.

A check step records `check_queued` with `data` field `step` (the check step ID) when it has to wait for a free check slot of its project; its event `step` is the workflow step index. A role step records `member_queued` with `data` fields `role` and `position` (one-based place among tasks waiting for the role) when every eligible member is busy, and `member_assigned` with `member`, `profile`, `provider`, and `waited_ms` when a member takes the step. Their event `step` is the workflow step index. A step's check repairs run on the same member without new events.

Steps on profiles with multiple models record a durable `model_selected` event
with `member`, `profile`, `model`, `strategy`, `reason` (`list_order` or
`least_tokens`), and `skipped` (exhausted models in list order). A change after
quota exhaustion records `model_fallback` with `member`, `profile`, `from`,
`to`, `reason` (`quota_limit`), `scope` (`model`), and the old model's
`resume_at`. Both events use the workflow step index. If every model is
exhausted, the `paused` event includes `exhausted` (model names), the
chosen `model` when one exists, and the earliest `resume_at`.

Hub events include `config_published`, with `data.revision`, `hub_paused`, with `data.source` (`operator` or `recovery`) and `data.reason`, and `hub_resumed`, with `data: {}`.

Agent event kinds are `agent_message`, `agent_tool_call`, `agent_tool_result`, `agent_file_change`, `agent_usage`, `agent_error`, `agent_session`, `agent_note`, and `agent_followup`. Their `data` contains `attempt_id` and `step_id` plus fields for the observation.

| Kind | Additional data fields |
| --- | --- |
| `agent_message`, `agent_error` | `text` |
| `agent_tool_call`, `agent_tool_result` | `tool`, `call_id`, `text` |
| `agent_file_change` | `path`, `change` |
| `agent_usage` | `prompt_bytes`, `fix_attempt`, `continuation`, and `usage` with `known`, `tokens_in`, `tokens_out`, `tokens_cached`, `tokens_reasoning`, and `cost` (`known`, `micro_usd`); `tokens_fresh`, the input tokens that no cache served, is present when the cache split is known |
| `agent_session` | `session_id` |

Empty strings are omitted. Agent payloads are limited to 4 KiB, with `truncated: true` when text or another field is shortened. Consecutive message chunks can share an event. Per attempt the feed keeps the first 500 observations, up to 100 additional tool calls, and up to 50 sampled observations from the rest. One usage event is recorded per agent invocation, including invocations without reported usage. Initial fix and continuation ordinals are zero; prompt bytes count the actual invocation prompt. Events correspond to step usage rows in invocation order within each task attempt and step. For Codex, absent or invalid input is unknown; absent or invalid cache counts leave the split unknown. Newly observed unknown cache counts are stored as null. Historical zero cache counts are ambiguous when the raw log is unavailable. Agent observations do not change task state.

### Task report

`GET /tasks/{id}/report` returns the audit report of one task and, in `children`, the report of every task it launched, recursively. It reads committed state only, all from one snapshot, and changes nothing. An unknown task returns 404.

```json
{"task":{"id":"t_0001","workflow":"coordinate","summary":"Ship the report","board_id":"T-1","status":"succeeded","source":"operator","branch":"goworker/t_0001","commit":"aaaa","handled":true,"handled_note":"merged by hand"},
 "brief":"Split the work",
 "choices":[{"id":"t_0002","workflow":"implement","brief":"Build the table","touches":"internal/cli/\ninternal/hub/"}],
 "steps":[{"step":0,"step_id":"implement","member":"alice","profile":"coder","provider":"fake","model":"gpt-x","waited_ms":250,"duration_ms":2000,"tokens_in":100,"tokens_cached":40,"tokens_out":20}],
 "checks":[{"step":1,"step_id":"check","result":"failed","exit_code":1,"scope_result":"in_scope","repaired":true,"failures":[{"package":"p/x","tests":["TestA"]}]},
           {"step":1,"step_id":"check","result":"passed","exit_code":0,"repaired":false}],
 "repairs":[{"step":0,"step_id":"implement","attempt":1,"state":"completed","scope_result":"in_scope","kind":"report","excerpt":"fixed the helper"}],
 "handoffs":[{"step":0,"step_id":"implement","kind":"handoff","excerpt":"{\"status\":\"done\"}"}],
 "approvals":[{"id":"ap_0001","step":2,"state":"changes_requested","revisions":0,"max_revisions":1,"feedback":"rename the helper"}],
 "out_of_scope":[{"step":0,"source":"note","text":"out_of_scope: flaky test in y"}],
 "totals":{"tasks":1,"steps":1,"duration_ms":2000,"waited_ms":250,"tokens_in":100,"tokens_cached":40,"tokens_out":20,"failed_checks":1,"repairs":1,"revisions":1},
 "tree_totals":{"tasks":2,"steps":2,"duration_ms":3000,"waited_ms":260,"tokens_in":107,"tokens_cached":42,"tokens_out":23,"failed_checks":1,"repairs":1,"revisions":1},
 "children":[{"task":{"id":"t_0002","workflow":"implement","status":"rejected","reason":"too broad","parent_id":"t_0001","source":"agent/t_0001"},
              "steps":[],"checks":[],"repairs":[],"handoffs":[],"approvals":[],"out_of_scope":[],
              "totals":{"tasks":1,"steps":0,"duration_ms":0,"waited_ms":0,"tokens_in":null,"tokens_cached":null,"tokens_out":null,"failed_checks":0,"repairs":0,"revisions":0},
              "tree_totals":{"tasks":1,"steps":0,"duration_ms":0,"waited_ms":0,"tokens_in":null,"tokens_cached":null,"tokens_out":null,"failed_checks":0,"repairs":0,"revisions":0}}]}
```

- `task` holds the task row. `summary` and `board_id` come from the task inputs of those names, `branch` and `commit` from the delivery, and `parent_id` and `source` say who launched the task.
- `brief` is the task's `brief` input. `choices` lists the tasks the task launched as a coordinator (not the replacements an operator creates with `recover retry`, which stay in `children` and the totals), each with its workflow, its `brief` input and its `touches` input (one path per line). Both are omitted when empty.
- `steps` has one row per recorded agent step run, in execution order, so a step that reruns after a revision or repair appears again. `member` is the team member that ran the step as recorded with its usage (a step with a fixed profile keeps its recorded member), and `model` is the model of that invocation when the profile names one. `waited_ms` is the time the step waited for a member, from `member_assigned`. Each placement is matched to the invocation that used it, by attempt and invocation order: a member is held for a step and its repairs, so the wait belongs to the first run after the placement, repairs on the held member show zero, and a revision (a new attempt) carries its own wait. A null token count is unknown, not zero.
- `checks` lists each project check that ended a step, in order. `result` is `failed` or `passed`. A failure has `exit_code`, `scope_result` and the failed packages and tests, and `repaired` is true when a completed repair followed it.
- `repairs` lists the automated repairs. `scope_result` is the classification of the failed check that triggered the repair. `state` is `completed`, `incomplete` while it runs, or `failed` when it started and the task ended without finishing it. A completed repair carries the `excerpt` of its handoff or report, cut at 2 KiB.
- `handoffs` has the output of each completed step, cut at 2 KiB (`truncated: true` when it was). `kind` is `handoff` for a validated typed handoff and `report` for report text.
- `task.handled` and `handled_note` appear once the operator marked a failed, interrupted or cancelled task handled; `status` can also be `rejected`. The reason of a task that ended with no changes or incomplete work is in `reason`.
- `approvals` lists the gates the task reached with their final `state`, `revisions`, the reviewer's `feedback`, and the `reason` of a rejection, each cut at 2 KiB.
- `out_of_scope` collects the agent notes that start with `out_of_scope` (`source: note`) and the `out_of_scope` field of handoffs (`source: handoff`), each cut at 2 KiB.
- `totals` sums the task alone and `tree_totals` adds every task below it, however deep. A token total is null when no step reported that count. `revisions` counts requested changes.
- The size limit is checked against the final serialized report (children and choices included) and kept under 4 MiB so the client, which reads up to 8 MiB, can read it. Anything cut sets `truncated: true` on the root and on each task whose detail was cut; as a last step every excerpt is shortened to 256 bytes. When a tree is larger, the latest tasks keep their row and totals but drop their evidence and carry `detail_omitted: true`. If that is not enough, the root drops its evidence too, then the latest tasks leave `children` and are counted in the parent's `omitted_tasks`, and finally the root's `choices` lose their text and then their tail (`omitted_choices` counts them). Free text in a task row, brief and choice is cut at 2 KiB. A task nested 256 generations deep lists no children and reports `omitted_tasks`, the number of tasks below it that only the totals count.
- Check outcomes (`check_passed`) and the repair lifecycle are read from events, so a passing rerun appears. Reports read the current state schema (see [State](STATE.md)).

### Task logs

`GET /tasks/{id}/logs` returns `{"logs":[...]}`, the logs the task's steps wrote, in the order they were written (an empty list when the task has none or they were pruned). Each entry is `{step, round, repair?, kind, size, at}`: `step` is the step ID, `round` is 1 for the first run of a step and grows when the step runs again after a usage-limit pause, `repair` is the number of the repair attempt that wrote it and is omitted for the original run, `kind` is `agent`, `check`, `lint` or `deliver`, `size` is in bytes, and `at` is when the log was last written. The log of a check's lint command has the step ID of the check plus `.lint`, and an implicit check has the step ID plus `.check`. The files themselves are named `<step>.log`, `<step>.<round>.log` from the second round, and live in `.fix-<n>/` for a repair; callers never name them.

`GET /tasks/{id}/logs?step=ID` returns the end of one log as `{step, round, repair?, kind, size, at, text, truncated}`. `size` is the size of the whole log. Without `round` and `repair` it reads the latest log of the step; `round=N` (from 1) and `repair=N` (from 0, the original run) pick another one. `tail=BYTES` (from 1) asks for fewer bytes than the bound of 64 KiB, which is also the default, and a larger value is cut to the bound. When the log is longer than that, `text` is the last bytes from the start of a line, so it can be shorter than `tail`; when one line is longer than the window it is cut inside that line, at the start of a character, and `truncated` is `true`. `round`, `repair` and `tail` need `step`; an unknown or repeated parameter, an empty `step`, or a value that is not a whole number in range returns `INVALID_REQUEST`. A task or step without a log, a pruned log, and a step ID that is not one of the task's logs return `NOT_FOUND`.

The daemon reads only the task's own artifacts directory and the `.fix-<n>` directories in it, and only regular files whose names it recognizes. It matches `step` against that listing and never builds a path from the request, and it skips and refuses symbolic links.

Text is returned as stored. The log of an agent step is the raw output of its provider, one JSON event per line, and the API does not turn it into readable text. A check or lint log is the plain output of the command.

### Stored diffs

`GET /tasks/{id}/diff` returns the diff that the latest step or repair of the task stored, as `{step, snapshot, patch}`. `patch` is the patch from the commit the task started from to its workspace at that point, as base64 of its raw bytes, at most 4 MiB. `snapshot` is the digest of that commit and the patch. `?snapshot=DIGEST` returns the diff with that digest instead: the `snapshot` of an approval's `subject` names the diff to review, and each `step_completed` event has its own.

A later round of a step replaces its diff, so the daemon checks the stored content against the digest and returns `NOT_FOUND` when none matches, as it does for a pruned diff and for a task that stored none. Any other parameter, a repeated one or an empty `snapshot` returns `INVALID_REQUEST`. The daemon reads only a regular file inside the task's own artifacts directory, at the path the step recorded, and refuses links that lead out of it.

### Review verdicts

`goworker status TASK` reads `GET /tasks/{id}/events`. A `step_completed` event whose `handoff` is true carries the step's typed handoff as `output`; the command copies its `verdict` and `findings` into `reviews`. It also lists each `approval_auto` and `approval_forced` event in `gate_decisions` (`kind`, `approval_id`, `policy`, `outcome`, `facts`, `reason`) and prints them with their facts on stderr.

### Usage

`GET /usage?days=N` reports attempts that started in the last `N` days. `days` is optional, defaults to 7, and is capped at 90. A value below 1, a non-integer, or an unknown or repeated parameter returns `INVALID_REQUEST`.

```json
{"days":7,
 "attempts":[{"task_id":"t_0001","attempt":1,"member":"coder","profile":"agent","provider":"codex","started_at":"2026-12-20T10:00:00Z","duration_ms":4200,"tokens_in":1200,"tokens_out":340,"tokens_cached":0,"tokens_reasoning":0,"cost_micro_usd":null}],
 "totals":[{"day":"2026-12-20","profile":"agent","provider":"codex","attempts":1,"unknown_attempts":0,"unknown_cost_attempts":1,"tokens_in":1200,"tokens_out":340,"tokens_cached":0,"tokens_reasoning":0,"cost_micro_usd":0,"duration_ms":4200}]}
```

`attempt` is the 1-based position among the task's attempts. Usage rows are aggregated per `(task, attempt, member, profile, provider)`, so an attempt that used two members or profiles yields two rows. `member` is omitted for a step that named a profile directly. A `null` count or cost means the adapter did not report it, which is different from `0`. Totals group rows by UTC start day, profile, and provider and sum only the values that were reported. `unknown_attempts` counts rows with no token usage and `unknown_cost_attempts` counts rows with no cost, so a total of `0` with a nonzero unknown count means no data, not free. Within a single profile and provider, an attempt that ran several agent steps reports the sum of the steps that reported usage. Costs are millionths of a US dollar.

### Storage retention

`GET /storage` summarizes per-attempt artifact files under the state directory.

```json
{"total_bytes":4096,"file_count":4,"eligible_bytes":3072,"protected_bytes":1024}
```

`POST /storage/prune` accepts `{"older_than":"720h","max_bytes":1048576,"dry_run":false}` (all fields optional; zero or omitted limits are not applied). It removes eligible artifact files and ephemeral stream events of `succeeded`, `failed`, `rejected`, and `cancelled` tasks older than `older_than` first, then the oldest remaining eligible items until bytes do not exceed `max_bytes`. Protected tasks (`queued`, `running`, `cancelling`, `awaiting_approval`, `ready`, `paused`, `waiting`, `interrupted`), unknown task directories, milestone events, the socket, lock, and workspaces are never modified. When ephemeral events are removed, the daemon records one summary `artifact_pruned` milestone event and runs `PRAGMA incremental_vacuum`.

```json
{"dry_run":false,"pruned":[{"task_id":"t_0001","path":"artifacts/t_0001/implement.log","size":1024,"sha256":"...","reason":"older_than"}],"pruned_bytes":1024,"pruned_count":1,"events_deleted":0,"remaining_bytes":3072}
```

Each deleted file records an `artifact_pruned` event on its task with `path` (relative to the state directory), `size`, `sha256` (computed before deletion), and `reason` (`"older_than"` or `"max_bytes"`). `events_deleted` reports the count of ephemeral stream event rows deleted (or matched when `dry_run` is `true`, leaving rows and events untouched). Negative limits or invalid durations return `INVALID_REQUEST` / `INPUT_INVALID`.

### Hub status

`GET /hub` returns one snapshot from the store.

```json
{"paused":false,"active_tasks":[],"max_slots":1,"queued":0,"revision":null,"held":[]}
```

`paused` indicates that dispatch is suspended until resume. `active_tasks` lists the tasks that hold an execution slot (running or cancelling) in ascending slot order, and is `[]` when idle. `max_slots` is the number of slots the active configuration allows. A waiting approval does not hold a slot, and a queued task of another project can run while it waits. `queued` counts tasks in the `queued` state. A `paused` task is not counted and does not hold a slot. `revision` is the active configuration ID or `null` before the first publication.

`paused_by` and `paused_why` appear while `paused` is true: `operator` with the reason given to `POST /pause` (possibly empty), or `recovery` with the interrupted task.

`held` lists, by project name, each project whose queued tasks wait for its unreconciled interrupted tasks, as `{"project":"repo","tasks":["t_0003"],"next_actions":["goworker recover show t_0003","goworker recover retry t_0003","goworker recover keep t_0003","goworker recover discard t_0003"]}`; the actions inspect and reconcile the oldest one. It is `[]` when no project is held. Other projects go on unless `paused` is true.

`autonomy_paused` appears while [autonomy is paused](CONFIGURATION.md#autonomy-pause), as `{"by":"operator","why":"..."}`. The event feed records `autonomy_paused` with `by` and `why`, and `autonomy_resumed` with `by`, both with `task_id: null`. `budget_exhausted` and `rail_blocked_admission` are described with [daily budgets](CONFIGURATION.md#daily-budgets) and [admission rails](CONFIGURATION.md#admission-rails).

### Pause and cancel mission

`POST /pause` is the operator's hand brake. It uses the same durable pause as an interruption: nothing new starts. A task that already runs keeps running and finishes, and tasks that wait for an approval or a quota reset keep their state; when one becomes ready it waits for resume. Submissions and trigger firings are still accepted and queue durably, so nothing is lost. The pause records a `hub_paused` event whose `data` holds `source` (`operator` or `recovery`) and `reason`. Pausing a paused hub changes nothing and keeps the first reason. `POST /resume` lifts it and records `hub_resumed`; it still refuses while interruptions are unreconciled.

`POST /tasks/{id}/cancel?tree=true` cancels the task and all its non-terminal descendants in one call, parents first, so a coordinator stops before the tasks it launched. Tasks that finished or are already cancelling are left alone and not listed. Each cancellation is audited like a single cancel. A finished root with live descendants still cancels the descendants.

## Triggers

`GET /triggers` returns `{"triggers":[...]}`, sorted by ID. Each entry includes `id`, `source`, `project`, `workflow`, `paused`, `failures`, and an `events` array with up to 20 recent trigger events, newest first. Schedule state can also include `cursor`, `pending`, `deferred` (the limit holding back the pending slot: `max_per_hour`, `max_per_day`, or `max_open`), `next_poll_at`, `last_polled_at`, and `last_error` (one line of at most 300 bytes, kept until a slot is admitted).

`POST /triggers/{id}/fire` accepts events for triggers configured with `source: fire`. Its JSON body contains a required `request_id` and an optional `data` object. Request IDs start with an ASCII letter or digit and may also contain dots, underscores, or hyphens. The full key `trig/<trigger-id>/<request-id>` is limited to 128 bytes. The `trig/` key prefix is reserved for trigger admissions. The response is the admitted task. Repeating a request ID with the same mapped inputs returns the original task with `deduplicated: true`, while different mapped inputs return `IDEMPOTENCY_CONFLICT`.

The pause and resume routes take no body and return `{"accepted":true}`. Both routes persist the runtime setting and retain the schedule cursor and any pending slot. A change records `trigger_paused` or `trigger_resumed`; repeating the current setting records nothing. Triggers use the same admission and task queue as direct submissions.

`trigger_fired`, `trigger_skipped`, `trigger_admitted`, `trigger_error`, `trigger_paused`, `trigger_resumed`, and `rail_blocked_admission` also appear in the global event feed. The event envelope has `task_id: null`, and `data` includes `trigger_id` and the item key where available. Admission events include the admitted task identifier inside `data`. Skips and errors carry a reason: `duplicate`, the limit name for a deferral, `catch_up: skip` or `catch_up: once` for passed-over slots (one event names only the latest slot passed over, however many were missed), `schedule changed` for a dropped pending slot, or a bounded error message.

## Provider connections

The operator's `GET /team` response includes `models` in profile order, and
`model_strategy` when the profile has more than one model. The existing `model`
field contains the first configured model, or an empty string for the adapter
default. `model_state` lists each named model with its observed quota state.

`GET /providers` returns `checked_at` and a `providers` array ordered as codex, claude, antigravity, and fake. Each row contains `id`, `installed`, nullable `version`, `auth`, nullable `login_command`, `quota`, and `models` (named models in the active configuration, sorted by name). Each model entry includes `model` and the same quota fields as the provider. An adapter with named models shows available quota while any named model is available. When all are exhausted, the adapter shows the earliest reset. Available quota has only `state`; an active pause also has `exhausted_at`, `renews_at`, and `reason`. Times are UTC. Connection results are cached for 60 seconds; quota is read on each request. Model exhaustion is tracked in memory and relearned after a daemon restart: until a model is refused again, only pauses of tasks still waiting for a limit mark it exhausted. `refresh=1` requests a fresh connection check, subject to a five-second cooldown. Other query parameters are rejected. Responses have `Cache-Control: no-store`.
