# Control socket API

The current HTTP contract between the daemon and local operator clients.

Go programs can use the [typed socket client](../client/README.md). The CLI uses the same client.

- **Transport:** HTTP/1.1 over the Unix socket `STATE_DIR/hub.sock`, mode 0600. Clients use `http://local`.
- **Trust:** only the local operator, the user who owns the state directory, can connect.
- **Operator token:** at every start the daemon writes a new random token to `STATE_DIR/operator.token` (mode 0600) and removes it on shutdown. The **Token** column of the [endpoint table](#endpoints) says what each route outside `/agent/v1/` needs. The daemon checks it on the route the router matched, however the path is encoded.
  - Every request, reads included, needs exactly one `Authorization: Bearer <token>` header.
  - The token is the current operator token. Where the **Token** column says `operate`, a live [scoped token](SECURITY.md#scoped-tokens) also works.
  - A scoped token on any other route fails with `403 PERSON_REQUIRED`.
  - A live agent token fails with `403 FORBIDDEN_AGENT`.
  - Without an `Authorization` header the request fails with `401 OPERATOR_TOKEN_REQUIRED`.
  - Any other `Authorization` value fails with `401 OPERATOR_TOKEN_INVALID`. That covers a wrong or earlier token, an expired or revoked scoped token, another scheme, and more than one header.

  The CLI, the desktop app, `goworker mcp`, and the [Go client](../client/README.md) read the file on each request. The CLI and `goworker mcp` read the file named by `GOWORKER_OPERATOR_TOKEN_FILE` instead when it is set. Agent routes under `/agent/v1/` use per-attempt agent tokens instead. See [Security](SECURITY.md) for what this protects against.
- **Encoding:** request and response bodies are JSON. A request body holds one JSON value, and unknown fields are rejected. A list is always in a named field of an object, such as `{"approvals":[...]}`.

## Stability

Within v2, endpoints, fields, error codes, and CLI exit codes are only added, never removed, renamed, or given another meaning. The same holds for the JSON that the CLI prints into a pipe, into a file, or with `--json`. Ignore the fields, event kinds, and values that you do not know: new ones can appear in any release. Tables and other text for people can change at any time. So can the text of `message` and of free-text reasons.

## Errors

An error from an endpoint handler has `code` and `message` fields. A path or method that matches no endpoint gets the router's plain `404` or `405` instead, before any token check.

```json
{"code": "REVISION_CONFLICT", "message": "human-readable detail"}
```

| Code | HTTP | CLI exit code | Meaning |
| --- | --- | --- | --- |
| `CONFIG_INVALID` | 400 | 2 | The configuration snapshot failed validation. |
| `EXPECT_REQUIRED` | 400 | 2 | Publication omitted the expected revision. |
| `INVALID_REQUEST` | 400 | 2 | Invalid query parameters, or a request body that could not be decoded, has unknown fields, holds more than one JSON value, or exceeds the endpoint limit. Also a missing or unknown `decision`, `feedback` with a decision other than `request_changes`, and a duration (`expires_in`, `older_than`) that does not parse. |
| `INPUT_INVALID` | 400 | 2 | Invalid workflow, project, key length, or input object. Also a pause `reason` over 200 bytes, a token name or lifetime that is not allowed, a negative prune limit, and the delivery cases listed under [Deliver](#deliver). |
| `NO_ACTIVE_CONFIG` | 400 | 2 | New admission requires a published configuration. |
| `REASON_REQUIRED` | 400 | 2 | Rejecting an approval, or approving a change that the rails block, requires a nonblank reason. |
| `FEEDBACK_INVALID` | 400 | 2 | Requesting changes needs nonblank feedback of at most 8 KiB. |
| `NOTE_INVALID` | 400 | 2 | Marking a task handled needs a nonblank note of at most 500 bytes. |
| `NOT_FOUND` | 404 | 3 | The task, approval, trigger, token, log, diff, or configuration is missing, or an ID is malformed. |
| `REVISION_CONFLICT` | 409 | 4 | The expected revision differs from the active revision. |
| `AUTHORITY_CONFIRMATION` | 409 | 4 | The new configuration changes execution authority, widens the rails, or raises a dispatch limit, and needs confirmation. The response has a `changes` array of the affected entries. It has a `stops` array of task IDs when the publication would hold unfinished tasks for a repin. |
| `TRIGGER_PAUSED` | 409 | 4 | The trigger is paused. |
| `AUTONOMY_PAUSED` | 409 | 4 | Autonomy is paused, so a manual trigger request, a task submitted by an agent, or a new task of a workflow with a coordinator step is refused. Send it again after the resume. |
| `RAIL_BLOCKED` | 409 | 4 | The rails refuse to admit the task ([admission rails](CONFIGURATION.md#admission-rails)) or protect the target of a delivery that does not [confirm it](#deliver). |
| `DELIVERY_FAILED` | 409 | 4 | The work could not go into the branch, which was left as it was. The message says why. |
| `TRIGGER_LIMIT` | 429 | 4 | A trigger admission limit was reached. Retry the same request ID later. |
| `IDEMPOTENCY_CONFLICT` | 409 | 4 | The key already belongs to a different request. |
| `EVIDENCE_CHANGED` | 409 | 4 | The approval hash or workspace evidence no longer matches. A changed workspace supersedes the pending approval. |
| `POLICY_CHANGED` | 409 | 4 | The authority of the approval step itself changed and the approval was superseded. |
| `REVISION_LIMIT` | 409 | 4 | The approval has used all its revisions. It stays pending and can still be approved or rejected. |
| `CONFLICT` | 409 | 4 | A revision changed during admission, or a transition conflicts with stored state. Also a token name that is already used and a new agent child beyond `max_children`. |
| `UNAUTHORIZED` | 401 | 6 | The agent bearer token on `/agent/v1/` is missing, malformed, unknown, or revoked. |
| `OPERATOR_TOKEN_REQUIRED` | 401 | 6 | An operator request has no `Authorization` header. |
| `OPERATOR_TOKEN_INVALID` | 401 | 6 | The credentials are neither the current operator token nor a live scoped token. See the operator token rules at the top of this page. |
| `PERSON_REQUIRED` | 403 | 6 | The scoped token may not do this: a person must, with the operator token. |
| `FORBIDDEN_AGENT` | 403 | 6 | A live agent bearer token was sent to an operator route. |
| `TOOL_DENIED` | 403 | 6 | On an agent route: the tool is not granted to the caller's profile or needs approval, or the profile may not submit the requested workflow. |
| `TOOL_INVALID_INPUT` | 400 | 2 | On an agent route: the tool input failed schema validation. |
| `TOOL_NOT_FOUND` | 404 | 3 | On an agent route: the tool is unknown or not granted to the caller's profile. |
| `TOOL_TIMEOUT` | 504 | 1 | On an agent route: the tool timed out. |
| `SHUTDOWN_UNAVAILABLE` | 501 | 1 | The daemon has no way to stop from the socket. |
| `INTERNAL` | 500 | 1 | Unexpected server error. |
| `WORK_NOT_SAVED` | 409 | 4 | A recovery `retry` could not save the work of a retained task, so nothing changed. Free up space or restore access to its files and retry. |
| `DISK_FULL` | 507 | 1 | Storage is full, so the state database could not save the write or the evidence of an approval could not be captured. Previously saved state stays intact, and the approval stays pending. Free up space and retry. |

The CLI exit code follows the HTTP status: 400 gives 2, 404 gives 3, 409 and 429 give 4, 401 and 403 give 6, and any other status gives 1. A request that gets no answer from the daemon gives 5.

## Task list

`GET /tasks?limit=N&before=TASK` returns `{"tasks":[...],"next":"t_0042"}`. `tasks` holds every unfinished task (any status other than `succeeded`, `failed`, `cancelled`, `interrupted`, and `rejected`) and the newest `limit` finished ones, in ascending `seq` order. Both query parameters are optional. An unknown or repeated parameter returns `INVALID_REQUEST`, and so does a `limit` that is not a positive integer. `limit` defaults to 200 and is capped at 1000. `before` is a task ID: only finished tasks older than it are returned. A malformed `before` returns `NOT_FOUND`. `next` is the oldest finished task in `tasks`. It is present only when older finished tasks remain. Pass it as `before` to read the next page. Unfinished tasks are in every page.

To keep the list small, a listed task's `inputs` holds only what a list shows. Each text is clipped to 256 bytes with a trailing `…`. `inputs_clipped: true` says that something was left out.

- `board_id` and `summary`, when they are non-blank text.
- The first non-blank line of the main text input, under its own name. The main text input is the first of `brief`, `issue`, `title`, `goal`, `prompt` and `request` that is text, then any other text input in name order.

`GET /tasks/{id}` returns the full `inputs`. Read it before resubmitting a task.

A listed failed or interrupted task has `superseded: true` when a newer task, anywhere in the history, has the same workflow, project, parent, base task and inputs. A resubmission leaves them the same. A failed parallel branch has it too, because its parent is the task to look at. `GET /tasks/{id}` and `POST /tasks` never set `superseded`.

A listed task whose work was delivered into another branch has its `integration`, so a commit there leads back to its task.

## Resources

```text
Task      {id, seq, revision, workflow, project, inputs, inputs_clipped?, status, step, attempt_id?, reason?, resume_at?, delivery?, steps?, deduplicated, source?, parent_id?, base_task?, acceptance?, children?, integration?, resolves?, resolved_by?, handled, handled_at?, handled_note?, superseded?}
Approval  {id, task_id, attempt_id, step, hash, subject, state, expires_at, revisions?, max_revisions?, feedback?, verdict?, findings?, risk?}
Revision  {id, data}
Event     {seq, task_id, kind, step, data, at}
```

Task `status`: `queued`, `running`, `cancelling`, `awaiting_approval`, `ready`, `succeeded`, `failed`, `rejected`, `cancelled`, `interrupted`, `paused`, `waiting`.

- `rejected` is terminal. It means the operator rejected the task's approval. An expired approval ends the task as `failed`.
- A `waiting` task holds no slot or project reservation. A coordinator waits for mail. A workflow step waits for its selected children or for autonomy to resume.
- A `paused` task keeps its workspace and step and holds no slot. Its `reason` says what resumes it:
  - `provider_limit` or `retry_window`: a usage limit. The daemon queues the task again at `resume_at` (UTC RFC 3339).
  - `budget`: a daily budget is spent. The task has a `resume_at`: the start of the next day in the daemon's time zone.
  - `login_required`: log in to the provider, then run `goworker resume`. There is no `resume_at`.
  - `config_changed`: run `goworker repin TASK`; see [Repin](#repin). There is no `resume_at`.
  - `decision_needed`: a value is missing for a decision, so a person chooses the path; see [Decisions](#decisions). There is no `resume_at`. The task holds no project reservation.
  - `answer_needed`: an agent asked for something that the task does not say; see [Questions of an agent](#questions-of-an-agent). There is no `resume_at`. The task holds no project reservation.
  - `start_approval`: a person has to approve the start of the task; see [Start approval](CONFIGURATION.md#start-approval). There is no `resume_at`. The task holds no project reservation.

Approval `state`: `pending`, `approved`, `rejected`, `expired`, `cancelled`, `superseded`, `changes_requested`. `revisions` counts the revisions requested at the same gate before this approval. `max_revisions` is the gate's limit. Both are omitted when zero. `feedback` holds the reviewer's request once the state is `changes_requested`.

`GET /approvals` and `GET /approvals/{id}` add three fields. They are not in the other places that carry an approval.

- `verdict` and `findings` come from the last reviewed step that returned a typed handoff with a string `verdict` field. `findings` is the handoff's `findings` field, or its `summary` when `findings` is empty, cut at 2 KiB.
- `risk` is present when the risk gate assessed the approval. It holds `policy` (`always`, `by_risk`, or `never`), `outcome`, `blocked`, `reasons`, and `codes`. `outcome` is `human`, or the automatic decision that the hub could not complete. `blocked` is true when a rail blocks the change. `reasons` lists the facts and rules that need a person. `codes` holds one stable code per reason, in the same order: `rail_blocked`, `rails_require`, `judge_needs_human`, `judge_verdict`, `policy_always`, `elevated_risk`, `check_not_passed`, `unconfined`, or `autonomy_paused`.

#### Actions

An approval of an [action step](CONFIGURATION.md#actions) has `action`, everywhere that an approval appears and on its inbox item. Approving it carries out that action, and the task stays at the step until it ends. Without `action` the task goes on to its next step.

- `step`, `name` and `kind`: the step, the built-in action or the tool, and `builtin`, `mail`, `webhook` or `code`. `about` is the description of the tool.
- `data`: the object that the action receives. `required` names its fields that need a value. `fixed` is true when it cannot be corrected, because it names what changes.
- `target`: the existing thing that changes, with any of `url`, `title`, `branch`, `commit`, `before`, `after`, and `checks` (`passed`, `failed` or `pending`). `default_branch` is what `branch` becomes when `data` names no `branch`. `protected` is a branch whose name `confirm_protected` has to repeat; without it the answer is `RAIL_BLOCKED`. `untested` says that nothing tests the result.
- `why`: `policy` (the step always asks), `rule`, `rails`, `autonomy` (it is paused), `protected`, `changed` (the target or the data is not what was approved), `failed` (it did nothing), or `uncertain` (nobody knows whether it happened, for example because the connection broke before the answer). `detail` adds the rule or the failure in words.
- `done`: the actions that already happened, as `{step, name, result?}`.
- `next`: the ones that follow, as `{step, name, data?, from?, asks}`. `from` names where the data that is not known yet comes from.

With `approve`, `data` replaces all the data of the action, up to 48 KiB. An approval opened to retry a failed or uncertain attempt includes the last attempted values in the action's `data`. Approve without replacement data to retry those values. If the workflow data or target has changed, the action opens another approval with `why: changed` before trying again. `skip` goes on without the action. `done` counts it as done and is only valid when `why` is `uncertain`. Data that the action cannot take returns `INPUT_INVALID`.

#### Approval hash

The approval `hash` is the SHA-256 digest of the serialized `subject` object. The subject covers these fields.

- `policy_revision` is the digest of the selected project's checkout and check command, the approval timeout, the ordered workflow step IDs, types, profile references and evidence references, fix attempt and revision limits, and the referenced profiles' adapters, executable bindings, access and network settings, and isolation modes.
- `snapshot` is the digest of the workspace base commit and captured diff at the gate.
- `risk` is the risk gate's report on the change, when there is one.
- `action` is the action that the approval is for, when there is one. A correction does not change the subject: it is in the `data` of the `approval_approved` event.
- `evidence` is the ordered list of reviewed steps. Each entry contains `step`, its `snapshot`, the state-relative diff path in `report`, the state-relative log path in `log` (slash-separated, such as `artifacts/t_0001/implement.log`), an optional bounded `output` excerpt, and `handoff`, present and true when `output` is the step's validated typed handoff. An untyped agent step or successful check can also carry `reply`, the bounded answer or standard output used by later steps.

Task `delivery`, when present, contains `branch` and the full `commit` ID recorded when the branch was created. The branch is gone once the work was delivered into another one, unless it was kept.

Task `resolves` is the ID of the task whose delivery conflicts this one [resolves](#resolve-a-conflict), and `resolved_by` lists the tasks that resolve this one's. `GET /tasks/{id}` returns both.

Task `integration` says where the work of a succeeded task stands on its way into a branch. `GET /tasks/{id}` returns it. `GET /tasks` returns it once the work is `delivered`. It has these fields:

- `state`: `pending`, `running`, `delivered`, or `failed`.
- `into`: the target branch. While `pending`, it is the branch a delivery uses by default, and it is omitted when there is none.
- `protected`: true when `into` is a protected branch. A delivery then needs `confirm_protected`, and a `delivered` one had it.
- `untested`: true when `into` is protected and the project has no check, so nothing tested the work.
- `method`, `commit`, `keep_branch`, `reason`, `conflicts`, and `at`.
- `actor`: an [actor](#actors) of kind `operator`, `auto`, or `workflow`.
- `log`: the state-relative path of the check's log.

A task in `failed`, `cancelled`, or `interrupted` can be marked handled. Every task carries `handled`, which is `false` until then. A handled task also carries `handled_at` (UTC RFC 3339) and `handled_note`. Clients count only unhandled tasks of those statuses as open failures.

Task `source` says who admitted the task. It is one of these:

- `operator`: a submission with the operator token.
- `token/<name>`: a submission with a [scoped token](SECURITY.md#scoped-tokens).
- `agent`: launched by an agent step with `task.submit`.
- `recovery`: a retry of an interrupted task.
- `trigger/<id>`: a configured trigger.

`parent_id` names the task that launched the task, or the interrupted task it retries. It is omitted for operator and trigger submissions.

`GET /tasks/{id}` also returns `steps` when agent step usage has been recorded. Each entry is `{step, step_id, member, profile, provider, duration_ms, tokens_in, tokens_out, tokens_cached, cost_micro_usd}` in execution order (`attempt_no`, then `seq`). `tokens_cached` counts input tokens served from the provider's cache. Unknown token counts and costs stay `null`, not `0`. It also returns `children`, the IDs of the tasks this task launched, oldest first, when there are any. `GET /tasks` and `POST /tasks` omit `steps` and `children`.

Revision `data` is the normalized manifest as base64-encoded JSON bytes.

Event `data` is a JSON object whose fields depend on the event `kind`. A workflow step emits `tasks_sent` with `step` (the step ID), `tasks` (the child IDs), and `wait` (a boolean). A parent waiting on workflow steps reports `status: waiting` and a readable `reason` identifying the children or explaining that sending is paused. The children have `source: workflow` and `parent_id`. Parallel branch tasks display the parent workflow and branch label in `workflow`. Submit the parent workflow to start a new run. A status change records an event whose `kind` is the new status, such as `queued`, `running`, `awaiting_approval`, `ready`, `paused`, `failed`, or `succeeded`. Its `data` can hold `attempt_id` and `reason`, and for `paused` also `resume_at`. A decision at an approval gate records the approval events below. Step completion events can include a bounded output excerpt and paths to the log and diff.

Event `seq` is a global sequence number. `task_id` is a string for task events and `null` for hub events. `step` is the zero-based workflow step index and is zero for hub events. `at` is a UTC RFC 3339 timestamp.

### Actors

Event `data` has an `actor` object, `{kind, name?}`, when someone asked for what the event records:

| `kind` | `name` | Who |
| --- | --- | --- |
| `operator` | none | A request with the operator token: the CLI or the desktop app. |
| `token` | the token's name | A request with a scoped token. |
| `agent` | the task ID | An agent step, through `/agent/v1/`. |
| `auto` | none | The daemon, by the configured approval policy or `rails.git.integrate`. |
| `workflow` | none | An [action step](CONFIGURATION.md#actions) that did not have to ask. |

An event without `actor` is the daemon moving its own work along, or was recorded before actors existed. `mailbox` events never have one. In a task report, each entry of `approvals` has `decided_by`, the actor who ended the approval.

## Endpoints

In the **Token** column, `Required` is the operator token. `operate` also accepts a [scoped token](SECURITY.md#scoped-tokens). `Agent token` is the per-attempt token of an agent step.

| Method and path | Purpose | Token |
| --- | --- | --- |
| `GET /config` | Active revision. 404 when none. | `operate` |
| `GET /config/doctor` | Active revision and project folder checks performed by the daemon. Returns `{revision, projects}`. Each project has `project`, `folder`, and `status` strings and an `ok` boolean that is true when all checks for the folder pass. 404 when no configuration is active. | `operate` |
| `POST /config` | Publish `{expected, config, confirm?, repin?}`. Use `"none"` for the first revision and send a self-contained normalized manifest as the `config` object. Body limit 2 MiB. | Required |
| `POST /config/preview` | Say what publishing `{config}` would change. Changes nothing. See [Configuration preview](#configuration-preview). Body limit 2 MiB. | `operate` |
| `GET /events` | Read the durable audit feed, optionally filtered by task and long-polled. | `operate` |
| `GET /hub` | Read the hub's dispatch state and active revision. | `operate` |
| `GET /whoami` | The `{actor, scope, expires_at?}` of the token the request carries. `scope` is `all` or `operate`. `expires_at` is set for a scoped token. | `operate` |
| `GET /tokens` | `{tokens}`, every scoped token as `{name, scope, state, created_at, expires_at, revoked_at?}`; `state` is `active`, `expired`, or `revoked`. | `operate` |
| `POST /tokens` | Create a scoped token with `{name, expires_in?}`. `name` has 1 to 32 lowercase letters, digits, hyphens, or underscores, and starts with a letter or digit. `expires_in` is a Go duration and defaults to `720h`. Returns the token with `path`, the file that holds the secret. A name already used returns `CONFLICT`. Body limit 4 KiB. | Required |
| `POST /tokens/{name}/revoke` | Revoke a scoped token and delete its file. Answers `{"accepted":true}`, also when repeated. An unknown name returns `NOT_FOUND`. | Required |
| `GET /triggers` | `{triggers}`, the active ones with their state and recent audit events. See [Triggers](#triggers). | `operate` |
| `POST /triggers/{id}/start` | Start a task of a trigger now with `{item?}`, an item that `POST /triggers/try` lists. See [Triggers](#triggers). Body limit 4 KiB. | Required |
| `POST /tools/try` | Connect an MCP server or a mail tool, or send a test message to a webhook, with `{tool, secrets?}`, and list what it offers. `tool` is a definition that need not be published, and its `command` may be a name on the daemon's `PATH`. Returns `{command?, tools: [{name, description?, read_only?}]}`. It can take 90 seconds. `secrets` are not kept. Body limit 128 KiB. | Required |
| `GET /functions` | The [tools made of code](CONFIGURATION.md#tools-made-of-code): `{functions, languages}`. A function has its `source`, `examples`, whether it is `published` and has a `draft`, what was read in its code (`inputs`, `outputs`, `keys`, `network`, `rehearsable`), and its `problems`. | `operate` |
| `POST /functions/{name}` | Keep a draft with `{description, language, source, outside, examples, unread?}`. Returns the function. Body limit 1 MiB. | Required |
| `POST /functions/{name}/check` | Compile the draft and run its examples. Returns `{function, passed, problems, examples}`. | Required |
| `POST /functions/{name}/try` | Run the draft once for real with `{input}`. Returns `{output?, error?, log?}`. Body limit 1 MiB. | Required |
| `POST /functions/{name}/publish` | Check the draft and put it in the configuration. `{confirm}` accepts a change of authority, as in `POST /config`. | Required |
| `POST /functions/{name}/discard` | Delete the draft, and the keys that no other tool uses. | Required |
| `POST /languages/{name}/install` | Download a language for the daemon alone. Only `go` can be downloaded. | Required |
| `GET /secrets` | List the names of the [secrets of tools](CONFIGURATION.md#secrets-of-tools) that have a value: `{names}`. | `operate` |
| `POST /secrets/{name}` | Keep a secret with `{value}`, one line of at most 8 KiB. No answer returns it. Body limit 16 KiB. | Required |
| `POST /triggers/try` | Show what a trigger would do with `{id?, trigger?, workflow?, password?}`, without starting anything. See [Triggers](#triggers). Body limit 512 KiB. | Required |
| `POST /triggers/{id}/fire` | Admit a manual event with `{request_id, data?}`. See [Triggers](#triggers). Body limit 128 KiB. | `operate` |
| `POST /triggers/{id}/password` | Sign in to the mailbox of a `mail` trigger with `{password}` and keep the password if the server accepts it. See [Triggers](#triggers). Body limit 4 KiB. | Required |
| `POST /triggers/{id}/pause` | Pause a trigger. See [Triggers](#triggers). | Required |
| `POST /triggers/{id}/resume` | Resume a trigger. See [Triggers](#triggers). | Required |
| `POST /triggers/{id}/key` | Give a `webhook` trigger a new key, which ends the one it had. See [Triggers](#triggers). | Required |
| `GET /webhooks` | How other programs can reach the `webhook` triggers. See [Triggers](#triggers). | `operate` |
| `GET /workflows` | What the team can do. See [Workflows](#workflows). | `operate` |
| `GET /tasks` | Every unfinished task and a page of the newest finished ones, in `seq` order, as `{tasks, next?}` with clipped `inputs`. See [Task list](#task-list). Query `limit`, `before`. | `operate` |
| `POST /tasks` | Submit `{workflow, project, inputs?, key?, base_task?, acceptance?}`. Omitted inputs default to an empty object. `key` is an idempotency key; repeating it with the same request returns the first task with `deduplicated: true`. `base_task` is the ID of the task to [build on](CONFIGURATION.md#building-on-another-task); one that cannot be built on returns `INPUT_INVALID` with the reason. `acceptance` has the [acceptance criteria](CONFIGURATION.md#acceptance-criteria). The reply comes after the task is committed. Body limit 128 KiB. | `operate` |
| `GET /tasks/{id}` | One task with per-step usage rows in `steps` when recorded, the tasks it launched in `children`, `integration` when it left work to deliver, its [decisions](#decisions) in `decisions` and `question`, and the [questions of its agents](#questions-of-an-agent) in `answers` and `answer_needed`. | `operate` |
| `GET /tasks/{id}/result` | What a task gives back: its answer, files, links, and branch. See [Task result](#task-result). | `operate` |
| `GET /tasks/{id}/events` | `{events}`, every event of one task, in order. | `operate` |
| `GET /tasks/{id}/diff` | The latest diff a step of the task stored, or with `?snapshot=DIGEST` the one an approval or step names. See [Stored diffs](#stored-diffs). Query `snapshot`. | `operate` |
| `GET /tasks/{id}/logs` | The logs of a task, or with `?step=ID` the end of one. See [Task logs](#task-logs). Query `step`, `round`, `repair`, `tail`. | `operate` |
| `GET /tasks/{id}/report` | Audit report of the task and the tasks it launched. See [Task report](#task-report). | `operate` |
| `POST /tasks/{id}/cancel` | Request cancellation. Answers `{"accepted":true}`. `?tree=true` cancels the tasks below it too and adds `cancelled`, the IDs it asked to stop, the task first. Any other value of `tree` returns `INVALID_REQUEST`. See [Pause and cancel mission](#pause-and-cancel-mission). A scoped token can only cancel a task it submitted, without `tree`. | `operate` |
| `POST /tasks/{id}/handle` | Mark a failed, cancelled, or interrupted task handled, or dismiss the failed delivery of a succeeded one. Takes `{note}`. See [Handle](#handle). Body limit 4 KiB. | `operate` |
| `POST /tasks/{id}/deliver` | Deliver the work of a succeeded task into a local branch with `{into?, method?, keep_branch?, dry_run?, confirm_protected?}`. Body limit 4 KiB. See [Deliver](#deliver). | Required |
| `POST /tasks/{id}/resolve` | Give the delivery conflicts of a succeeded task back to the team with `{into?}`. Body limit 4 KiB. See [Resolve a conflict](#resolve-a-conflict). | Required |
| `POST /tasks/{id}/repin` | Move a task held for a repin, or paused by a usage limit, to the active configuration and queue it again. See [Repin](#repin). | `operate` |
| `POST /decisions/try` | The path that a decision step gives for some values, with `{decision, values?}`. It runs no agent and stores nothing. Body limit 128 KiB. See [Decisions](#decisions). | `operate` |
| `POST /tasks/{id}/path` | Choose the path of a task paused with `decision_needed`, with `{decision, path}`, and queue it again. Body limit 4 KiB. See [Decisions](#decisions). | Required |
| `POST /tasks/{id}/answer` | Answer the question of a task paused with `answer_needed`, with `{number, answer}`, and queue it again. Body limit 64 KiB. A scoped token can only answer for a task it submitted and the tasks below it. See [Questions of an agent](#questions-of-an-agent). | `operate` |
| `POST /tasks/{id}/start` | Approve or reject the start of a task paused with `start_approval`, with `{decision, reason?}`. `decision` is `approve` or `reject`; `reason` has at most 2000 bytes. Any other task answers `CONFLICT`. Body limit 16 KiB. | Required |
| `GET /tasks/{id}/recovery` | Inspect an interrupted task and its recovery choices. See [Recovery](#recovery). | `operate` |
| `POST /tasks/{id}/recovery/{action}` | Reconcile with `discard`, `keep`, or `retry`. See [Recovery](#recovery). | Required |
| `GET /inbox` | What needs the operator, as `{items}`. See [Inbox](#inbox). | `operate` |
| `GET /approvals` | `{approvals}`, the pending ones, each with `verdict`, `findings`, and `risk` when they apply. See [Resources](#resources). | `operate` |
| `GET /approvals/{id}` | One approval with its subject, and `verdict`, `findings`, and `risk` when they apply. | `operate` |
| `POST /approvals/{id}` | Decide with `{decision, hash, reason?, feedback?, data?, confirm_protected?}`. `decision` is `approve`, `reject`, `request_changes`, or, on an approval with an [action](#actions), `skip` or `done`. A body without it fails with `INVALID_REQUEST`. Send the full subject hash for every decision, a `reason` when rejecting, and `feedback` when requesting changes. `feedback` is only valid with `request_changes`, and `data` and `confirm_protected` with `approve`. Answers `{"accepted":true}`. The body limit is 96 KiB, so feedback with many characters that JSON escapes can be refused before the 8 KiB feedback limit applies. A scoped token can only request changes. | `operate` |
| `GET /usage` | Per-attempt usage and daily totals by profile and by model. See [Usage](#usage). | `operate` |
| `GET /team` | `{members}`, the team roster sorted by name. See [Provider connections](#provider-connections). Each member has `name`, `role`, `description`, `profile`, `adapter`, `model`, `models`, `model_strategy`, `alternates`, `adapter_strategy`, `model_state`, `access`, `network`, `tools`, `mcp` (server names, never env or args), `skills`, `usage_7d`, and its load. `usage_7d` holds the usage of the last 7 days, and a value is `null` when unknown. The load is `max_parallel`, `running` (task IDs holding a place on the member), and `queued` (task IDs waiting, in service order). A task that may run on any member of its role is queued under each of them. | `operate` |
| `GET /team/work` | What each member did in the tasks that ended lately. See [Work of the team](#work-of-the-team). | `operate` |
| `GET /limits` | Provider subscription usage and reset times. See [Provider usage limits](#provider-usage-limits). | `operate` |
| `GET /models`, `GET /models/{provider}` | Model catalogs from locally installed provider CLIs. See [Provider model catalogs](#provider-model-catalogs). | `operate` |
| `GET /providers` | Provider installation, connection, and quota state; `?refresh=1` rechecks connections. See [Provider connections](#provider-connections). | `operate` |
| `GET /storage` | Artifact disk usage totals (eligible vs. protected). See [Storage retention](#storage-retention). | `operate` |
| `POST /storage/prune` | Prune eligible artifact files by age and/or byte budget. Body limit 4 KiB. See [Storage retention](#storage-retention). | Required |
| `POST /shutdown` | Stop the daemon as `SIGTERM` does. It answers `{"accepted":true}`. Then the processes of running tasks end, those tasks become `ready` at the same step for the next daemon, and the socket closes. `goworker stop` calls it. | Required |
| `POST /pause` | Stop dispatching new work until resume. Optional `?reason=`, at most 200 bytes, else `INPUT_INVALID`. Answers `{"paused":true}`. See [Pause and cancel mission](#pause-and-cancel-mission). | Required |
| `POST /resume` | Unpause after reconciliation. `?force=true` overrides unresolved interruptions; any other value of `force` returns `INVALID_REQUEST`. Answers `{"resumed":true}` and, while projects stay held, `held`. See [Recovery](#recovery). | Required |
| `POST /autonomy/pause` | Stop automatic approvals, coordinator wakes, and trigger admissions; optional `?reason=`, at most 200 bytes, else `INPUT_INVALID`. Answers `{"paused":true}`. See [Autonomy pause](CONFIGURATION.md#autonomy-pause). | Required |
| `POST /autonomy/resume` | Allow them again. Answers `{"paused":false}`. Approvals left pending stay with a person. | Required |
| `POST /start-approval` | Turn the [start approval](CONFIGURATION.md#start-approval) on or off with `{"on":true}`. Answers the same body. | Required |
| `GET /agent/v1/help` | Agent profile, granted tools summary, and available commands. | Agent token |
| `GET /agent/v1/tools?query=` | `{tools}`, the tools granted to the calling agent profile. | Agent token |
| `GET /agent/v1/tools/{name}` | Tool description and input schema. A tool that is not granted returns `TOOL_NOT_FOUND`. | Agent token |
| `POST /agent/v1/tools/{name}/call` | Call a granted tool through the broker under the session's task and profile. The body is the tool input, at most 64 KiB, and defaults to `{}`. Answers `{output, truncated}`. | Agent token |
| `POST /agent/v1/tasks` | Submit `{workflow, project?, inputs?, base_task?, acceptance?}` as a child task. Without `project` it runs in the project of the calling task; another one must be in `projects` of the tool definition, else `TOOL_DENIED`. Body limit 64 KiB. `base_task` must be a task of the same mission, else `INPUT_INVALID`. The calling profile needs the `task.submit` grant with the workflow listed in its definition, else `TOOL_DENIED`. Replies `{id, workflow, project, status, step, source, parent_id, waits_for?, deduplicated?}`, with `source` set to `agent/<task_id>`. An identical repeated call returns the existing child with `deduplicated: true`. A new child beyond the definition's `max_children` (default 3) fails with `CONFLICT`. | Agent token |
| `GET /agent/v1/tasks/{id}` | Status of the calling task or a child sent by one of its agents or workflow steps, as `{id, workflow, project, status, step, source}`. A child sent by a workflow step has `source: workflow`. Any other task returns `NOT_FOUND`. | Agent token |
| `POST /agent/v1/notes` | Append `{text}` as an `agent_note` event on the calling task. `text` is nonblank and at most 4 KiB, else `INPUT_INVALID`. Answers `{"accepted":true}`. | Agent token |
| `GET /agent/v1/team` | `{members}`, each with only `{name, role, description}`. It never exposes profiles, tools, MCP servers, skills, models, or usage. | Agent token |

### Workflows

`GET /workflows` lists the workflows of the active configuration as `{workflows}`, sorted by name. It is where another program finds out what it can ask for. Each one has:

- `name`, and the `description` that the configuration gives it;
- `projects`: the ones that a task can work on;
- `inputs`: what to send in `inputs` of `POST /tasks`. Each has `name`, `description`, `type`, `required`, `max_bytes`, and `enum` when they apply;
- `starts_from`: the input with the branch or pull request that a task starts from, if any;
- `returns`: the fields of `data` in the [result](#task-result), or an empty list when the answer is text. A `list` also has `max_items` and the `fields` of each item;
- `changes_files`, `actions` (what it does outside the workspace, such as `open_pull_request` or the name of a tool), and `needs_person`, when a step may wait for an approval.

### Task result

`GET /tasks/{id}/result` is the short answer to "what did I get?". The [report](#task-report) says how the work was done. It has:

- `task`, `workflow`, `project`, `status`, `reason`, and `finished`, which is `true` when the task never runs again. Before that, the rest is what there is so far, and `answer_needed` has the question that the task waits on, if any;
- `step`: the last step that did work and was not there only to judge it. Its answer is in `data` when the step declares an `output`, and in `text` otherwise. `text_truncated` is `true` when a part of it is missing: an answer keeps its first 256 KiB, and a task from before 2.0.1, or one whose files were [pruned](#storage-retention), only its end;
- `branch` and `commit` of finished work that changed files;
- `changed_files`, at most 500, with `files_omitted` for the rest. `files_unknown` is `true` when the change can no longer be read;
- `actions`: each action step that ended, as `{step, name, skipped?, data}`. `data` is what the action answered, such as the `url` of a pull request.

### Inbox

`GET /inbox` returns `{"items":[...]}`, and `ready` when finished work waits for a delivery. `items` lists what needs the operator, in this order:

1. A paused autonomy, as an item of kind `autonomy_paused`. It has no task, the pause reason as `reason`, and the action `goworker autonomy resume`.
2. Pending approvals, kind `approval`.
3. Open `failed` or `interrupted` tasks that are not handled, and interrupted tasks that hold their project or retain unsaved work, kind `failure`. Those two stay listed until they are [recovered](#recovery), even if handled or replaced. Any other failed or interrupted task that a newer identical task replaced is not listed.
4. Succeeded tasks whose last delivery failed, kind `delivery`. A conflict is left out while a task [resolves](#resolve-a-conflict) it.
5. Triggers that stopped working, kind `trigger`: those that failed 10 times in a row, which takes about nine minutes, and are not paused. An item has no task. It names its trigger in `trigger_id` and has the last error as `reason`. Its actions are `goworker triggers log ID` and `goworker triggers pause ID`, after `goworker triggers password ID` for a mailbox. It leaves the list when the trigger works again.
6. `paused` tasks, kind `paused`: those without `resume_at` first, then by `resume_at`. A task paused on a spent budget has kind `budget`, with `resume_at` and no `reason`.
7. Coordinators that used every wake, kind `coordinator`.

`ready` lists the succeeded tasks whose work is still only on its own branch, newest first, with kind `ready`. Nothing stops while they wait. It leaves out the work that a later task [built on](CONFIGURATION.md#building-on-another-task), which arrives with that task, and the work whose branch you deleted or merged with Git. An item leaves the list when it is delivered, or with `goworker handle TASK --note "..."`.

Each item has `kind`, `task_id`, `workflow`, `project`, `status`, and `next_actions`, the exact `goworker` commands that resolve it. It also has `reason` and `summary` when they are not empty. `summary` is the input of that name or, without it, the first line of the task's main text. The other fields depend on the kind:

- A `failure` item that holds its project names it in `holds`. Its actions are `goworker recover show`, `retry`, `keep`, and `discard`.
- A `failure` item whose partial work could not be saved has `retained: true`. It holds no project, and its workspace has the only copy of the work. Its actions are the same `goworker recover` ones. `retry` is absent for a parallel branch or a task that resolves a conflict.
- Any other `failure` item has the actions `goworker handle TASK --note "..."` and `goworker resubmit TASK`, and for an interrupted task `goworker recover show TASK`.
- An `approval` item adds `approval_id`, `hash`, `step`, `step_id`, `member`, `revisions`, `max_revisions`, `verdict`, `findings`, and `risk`, as on an approval. `step_id` and `member` are set when usage was recorded for the step. Its actions are `goworker approve TASK`, `goworker request-changes TASK --feedback -` while revisions remain, and `goworker reject TASK --reason "..."`.
- An `approval` item of an [action](#actions) adds `action`. Its approve command carries `--confirm-protected BRANCH` when the branch is protected, and `goworker approve TASK --skip` follows, with `--done` before it when nobody knows whether the action happened.
- An approval whose change the rails block has the `reason` `rail_blocked`, and its approve action is `goworker approve TASK --reason "..."`.
- A `delivery` item has the failure as `reason` and the conflicting files as `conflicts`. Its actions repeat the delivery as it was asked for, with `goworker deliver TASK`, return a conflict with `goworker resolve TASK`, or dismiss it with `goworker handle TASK --note "..."`.
- A `paused` item has the pause reason as `reason`. A usage limit also adds `resume_at`. The actions are `goworker repin TASK` and `goworker cancel TASK` for `config_changed`, `goworker resume` for `login_required`, and `goworker resubmit TASK --cancel` for a usage limit. For `decision_needed` the item adds `step`, `step_id`, and the `question` of the [decision](#decisions), and the actions are one `goworker choose TASK PATH` for each path and `goworker cancel TASK`. For `answer_needed` it adds `step`, `step_id`, and the question in `answer_needed`, and the actions are `goworker answer TASK "..."` and `goworker cancel TASK`. For `start_approval` they are `goworker approve TASK` and `goworker reject TASK --reason "..."`.
- A `disk` item names no task. Its `reason` says how much room is left and what to do. It comes first while no task can start, and last while it is only a warning. `GET /hub` has the same in `disk`: `free_bytes`, `minimum_bytes`, `blocked` and `message`.
- A `budget` item has the action `goworker cancel TASK`, because the task resumes by itself.
- A `coordinator` item has the actions `goworker status TASK` and `goworker cancel TASK --tree`.
- A `ready` item has the default target of the delivery in `into`, when there is one. Its actions are `goworker deliver TASK`, `goworker diff TASK`, and `goworker handle TASK --note "..."`.

### Recovery

`GET /tasks/{id}/recovery` inspects an interrupted task. Any other task returns `CONFLICT`. It returns `workspace` when the retained workspace exists, `has_changes`, optional `changes_error`, `process_group`, the last 20 `events`, available `actions`, and `reconciled`.

- `has_changes` says whether the workspace files differ from the commit the task started from. It is `null` when there is no workspace or Git cannot inspect it.
- `process_group` is always `unknown`, because the store does not record proof that a process group is gone. Inspect possible orphan processes before acting.
- `actions` is `["discard","keep","retry"]`, without `retry` for a parallel branch or a task that resolves a conflict, or empty once the task is reconciled.

`POST /tasks/{id}/recovery/discard` removes the workspace. `keep` creates `goworker/<task_id>-recovered`, or the next free name, at a new commit of its current contents using the project Git identity, then removes the workspace. `retry` queues a new task with the original workflow, project, inputs, revision, and base task, and records `source: recovery/<task_id>` on its queued event. `retry` first saves the workspace changes as the partial work of the interrupted task, then removes the workspace. When it cannot save them, the workspace stays. A [retained](#inbox) task is then not retried: the request fails with `WORK_NOT_SAVED`, queues nothing, and the task keeps waiting for a decision.

The response is `{"accepted":true}` with `task_id` for a retry and `branch` and `commit` for keep. An unknown action or a task that is not interrupted returns `CONFLICT`. Each action is available only once. It records `recovery_discarded`, `recovery_kept` (with `branch` and `commit`), or `recovery_retried` (with `task_id`), followed by `reconciled`. Unless the task was already handled, it then records `handled`.

`POST /resume` returns `CONFLICT` naming the unresolved task and its commands until every interruption that paused dispatch is reconciled. `POST /resume?force=true` overrides that check and records `resume_forced`. Neither releases a held project. The answer lists the projects still held in `held`, as `GET /hub` does.

### Configuration preview

`POST /config/preview` takes `{config}`, the same object as `POST /config`, and compares it with the active revision. It runs no code. The answer always has these keys:

- `active`: the revision it was compared with, or `none`. Send it as `expected` to publish exactly what was compared.
- `changes`: the differences, permissions first. Each has a `kind` (`added`, `removed` or `changed`), a `thing` (`tool`, `project`, `profile`, `member`, `workflow`, `step`, `trigger`, `skill`, `rule`, `webhooks` or `setting`) and `permission`, true when it changes what may run, what may start work, or what a rule lets through. `name` is the ID, or the path of a rule or a setting. `workflow` and `project` say where a step or a rule is, and `within` the branch or path of a step inside another one. `field` is the path of what changed; without it, the whole thing was added or removed. `old` and `new` are the values. `secret: true` says that they leave out a secret, as `(not shown)`, or that both are missing because only the secret changed.
- `authority`: what the publication asks to confirm, as in the `changes` of `AUTHORITY_CONFIRMATION`.
- `stops`: the unfinished tasks that the publication would hold for a repin.

### Repin

Only a person can publish with `POST /config`. Set `repin: true` to move the unfinished tasks whose remaining steps would lose authority, plus tasks already held for `config_changed`. The usual `expected` and `confirm` checks still apply. The choice covers only this publication. The revision response includes `repinned` (task IDs) and `repin_conflicts` (task ID to reason), omitting empty fields. A conflict leaves that task on its old revision and does not fail publication. Running tasks finish their current step, including its continuations, fix attempts and model fallbacks, and switch at the next one. The exception is a running step whose own authority changed: it gets no further continuation, fix attempt or fallback under the old permissions, and goes on under the new revision without waiting for a person. A pending approval or one approved but still queued is superseded and reopened under the new policy. Quota pauses retain their deadline unless a new choice can run sooner.

Before each step, and before each continuation, fix attempt, and model fallback within a step, the executor compares that step's authority in the task's revision with the active revision. The authority covers:

- the project root, and the check command for a check step;
- the step's own settings;
- its profile, or the members its role had in the task's revision;
- the tool definitions those profiles are granted.

Changes elsewhere leave the task running. Examples are a new workflow, a new profile, or a member added to the role.

When the step's authority differs, the attempt ends and the task becomes `paused` with the reason `config_changed`. The daemon log names the step. The task keeps its workspace, completed steps, provider session, and project reservation. Approving a gate checks only the gate step, because every later step is checked when it runs.

`POST /tasks/{id}/repin` takes no body. It answers with the task, now `ready` on the active revision at the same step. It records a `repinned` event whose `data` holds `from` and `to` revision IDs, then a `ready` event with the reason `repinned`, or `limit_skipped` after a usage limit. A task paused by a usage limit (`provider_limit` or `retry_window`) can move too, so that another provider goes on with it: publish a configuration that gives its member one, then repin. The new provider starts from the partial work in the workspace. It fails with `409 CONFLICT` when:

- the task is neither held for a repin nor paused by a usage limit;
- the task already has the active configuration;
- the active configuration no longer runs the workflow on the project;
- the workflow's steps before the task's step changed IDs or order;
- the task's inputs no longer validate.

Cancel also works on a held task.

### Decisions

`GET /tasks/{id}` lists the paths that the task took in `decisions`, in order. The [report](#task-report) has the same list, without `label`. Each one has:

- `step`: the ID of the decision step;
- `path` and `label`: the path taken, and how a person reads it;
- `by`: `rules`; `unknown`, when a value was missing and the workflow names the path for that; `person`; or `kept`, when a later round reaches the decision again and keeps the path;
- `now`: in a later round, the path that the rules give when it is not the one the task keeps;
- `missing`: the fields without a value that left the choice open;
- `readings`: the rules read until a path was taken. Each has `path`, `field`, `is`, `value`, `met` (`yes`, `no`, or `unknown`), and `got`, the first 200 bytes of the value it found, which is absent when there was none.

A task paused with `decision_needed` also has a `question`: `step`, `missing`, `readings`, and `paths`, the ones to choose from. Each path has `name`, `label`, and `finish` when the task ends after its steps. The question is in its inbox item too.

`POST /tasks/{id}/path` takes `{decision, path}`, with the `step` of the question and the `name` of a path. It answers with the task, now `ready` at the step after the decision. The task goes on once its project has a free reservation. A person must choose: a scoped token gets `403`. It fails with `INPUT_INVALID` when the decision has no such path, and with `409 CONFLICT` when the task does not wait on that decision, for example because someone else already chose.

`POST /decisions/try` rules on values without a task, with the same evaluator. `decision` is the step as the [configuration](CONFIGURATION.md#decisions) writes it, in JSON; the steps inside its paths can be left out. `values` holds a text, a number, a boolean, or a list of texts for each field that the rules read. A field that is `null` or not there is missing. The answer has `path`, `label`, `by`, `missing`, and `readings`. Without a `path`, a person would have to choose. A decision with errors returns `CONFIG_INVALID`, and a field that no rule reads returns `INPUT_INVALID`.

### Questions of an agent

An agent step with [`asks`](CONFIGURATION.md#questions-of-an-agent) can stop to ask for something that the task does not say. The task pauses with `answer_needed`, and the task and its inbox item have the question in `answer_needed`: `number`, which counts the questions of the task from 1, `step`, and `text`, at most 4 KiB.

`POST /tasks/{id}/answer` takes `{number, answer}`, with the `number` of the question and an answer of at most 8 KiB. It answers with the task, now `ready` at the same step. The task goes on once its project has a free reservation, and every later step gets the question with its answer. An answer that is empty or too long fails with `INPUT_INVALID`, and one to a question that the task does not wait on with `409 CONFLICT`.

`answers` of a task has the questions that got an answer, in order, each with `number`, `step`, `text`, `answer`, `by` (an [actor](#actors)), and `at`. The text of a question comes from a model: read it as a request for data, and never answer with a secret.

### Handle

`POST /tasks/{id}/handle` takes `{"note":"..."}` and answers `{"accepted":true}`. The note is nonblank and at most 500 bytes, else `NOTE_INVALID`. It records a `handled` event whose `data` holds `note`. For a succeeded task whose work was not delivered, it only takes the task out of the inbox, and you can still deliver it. A task in any other status fails with `409 CONFLICT`. Handling a handled task again replaces the note and records another event. Handling changes no task status and does not release a dispatch pause.

### Deliver

`POST /tasks/{id}/deliver` follows the rules of [delivery into a branch](CONFIGURATION.md#delivery-into-a-branch) and answers with the task's `integration`. `method` is `merge` or `squash`. An empty field takes the value of `rails.git.integrate`, then the task's base branch and `merge`.

The request stays open while the project check runs, so give it no short timeout. Closing it stops the delivery if the branch has not moved yet. Repeating a delivery that finished returns it unchanged.

The request fails with:

- `409 CONFLICT` when the task has no work to deliver, or was delivered into another branch.
- `400 INPUT_INVALID` for a branch that does not exist, an unknown `method`, the task's own branch as `into`, or when no target is known.
- `409 RAIL_BLOCKED` for a protected branch that is not confirmed.
- `409 DELIVERY_FAILED` when the merge, the check, or the move fails.

Only a `DELIVERY_FAILED` that is not a dry run is recorded.

A protected target needs `confirm_protected` with the exact name of the target branch, such as `{"into":"main","confirm_protected":"main"}`. Send it only after a person confirmed that branch by name. Without it, or with another name, the answer is `RAIL_BLOCKED` and its message says how to confirm. A dry run needs no confirmation. It merges without running the check, moves nothing, records nothing, and answers with `protected` and `untested`, so a client can ask with the right words. A `confirm_protected` that names anything but the target of an unprotected delivery is `400 INPUT_INVALID`.

A delivery records `delivery_started`, `delivered`, and `delivery_failed` events. Their `data` has the fields of `integration` except `state` and `at`, at most 4 KiB. Conflicts beyond that are left out. `protected: true` in `delivered` records that a person confirmed a protected branch. `workspace_created` records the `branch` a task workspace started from.

### Resolve a conflict

`POST /tasks/{id}/resolve` takes `{"into":"BRANCH"}`, or `{}` for the branch of the last delivery, else the default target. It queues a task of the same workflow that starts from the approved work merged with that branch, and answers with it, with `resolves` set. No branch moves. While that task can still be delivered, repeating the request returns it with `deduplicated: true`. The rules are in [conflicting deliveries](OPERATING.md#conflicting-deliveries).

It fails with `409 CONFLICT` when the task has no work to deliver, was already delivered, or merges cleanly into the branch, and with `400 INPUT_INVALID` for a branch that does not exist. The new task cannot be copied: submitting its `base_task` with its `acceptance` fails with `400 INPUT_INVALID`, and recovering it with `retry` fails with `409 CONFLICT`. After it failed, was rejected or cancelled, or was recovered with `keep` or `discard`, this request creates a new one.

It records a `conflict_returned` event on the original task, with `{task, into}`. The `queued` event of the new task holds in `resolve` the commits of both sides and the conflicting files.

The desktop API forwards `POST /tasks/{id}/resolve` and returns the queued task in the desktop task format. Desktop tasks include `resolves` and `resolved_by` when the daemon supplies them.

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

Each item in `events` has the Event shape above. `next` is the last returned `seq`, or the requested `after` when the list is empty. `more` is `true` when later events already wait, so a client that reads a long history can refresh what it shows once, after the last page. It is absent otherwise. Save the cursor after handling the page and pass it as `after` to continue after a disconnect or daemon restart. Keep the same task filter when resuming a filtered feed.

Approval decisions record `approval_approved`, `approval_rejected`, `approval_expired`, `approval_cancelled`, and `approval_superseded`. Their `data` has `approval_id`, `subject_hash`, and `reason`. An answer to an action adds `answer` (`skip` or `done`), `data` and `confirm_protected` when they were given. `approval_changes_requested` has `data` with `approval_id`, `subject_hash`, `revision` (the number of this request at the gate), and `feedback_length`. The feedback text is stored with the approval and returned by `GET /approvals/{id}`. It is never in the event.

A `check_passed` and a `check_failed` observation both include `duration_ms` and, when the check waited for a free check slot, `queued_ms`. `duration_ms` is the run time of the check command plus `check.lint` when it ran.

A `check_failed` observation also includes the failed check evidence and these fields:

- `output` holds at most 4 KiB. It is the end of the output. When the output is longer and the part left out has lines that report a failure, `output` holds up to 2 KiB of those lines first under `Lines that report a failure:`, then the end under `End of the output:`.
- `exit_code`.
- `scope_result`: `in_scope`, `out_of_scope`, or `unknown`.
- `failures`, optional: a sorted array of objects with `package` and `tests`. The diagnostics are capped at 32 packages, 64 distinct package/test pairs, and 8 KiB of JSON. They need a complete, unambiguous log within those bounds.

The result stays `unknown` when retries are disabled (`max_fix_attempts: 0`) or exhausted. An `out_of_scope` result ends the task with `check_failed_out_of_scope` and the state-relative check log. The task stays at the failed check and emits no `fix_attempt_started` for that failure. These diagnostics belong to the observation and are excluded from approval evidence. A failure of the `check.lint` command is always `in_scope` and has no `failures`. The configured `check.format` and `check.lint` are part of project and workflow authority.

The risk gate records `approval_auto` with `data` fields `approval_id`, `policy`, `outcome` (`approve` or `request_changes`), `facts` (strings such as `block secrets: private key in a.go`), and `judge` (`verdict`, `needs_human`, `risk_reasons`), at most 4 KiB. `approval_id` and `judge` can be absent. A person approving a blocked change records `approval_forced` with `approval_id`, `policy`, `outcome`, `facts`, and `reason`. See [risk-based approval](CONFIGURATION.md#risk-based-approval).

An action step, and a tool step whose tool acts outside, record `tool_started` with `data` fields `step` (step ID) and `tool` just before it acts. A task that stops between that event and the end of the step becomes `interrupted` at a tool step, and asks again at an action step.

An `open_pull_request` action records `branch_pushed` with `data` fields `branch` and `commit` once the remote confirms that its push made the branch.

A step with `rework` that sends the work back records `review_revise` with `data` fields `step` and `target` (step IDs), `round` (one-based), `max_rounds`, `verdict`, and `findings` (at most 600 bytes). Its event `step` is the reviewing step's index. See [review rounds](CONFIGURATION.md#review-rounds).

A continued agent step records `step_continued` with `data` fields `step` (step ID), `profile`, `provider`, `ordinal` (one-based count of continuations of that step), `fix_attempt` (0 outside a check fix), and `previous_log` (state-relative path of the invocation that ended unfinished). Its event `step` is the workflow step index. The event carries no session ID or prompt, and `goworker watch` prints it like any other event. A task whose step stays incomplete after the profile's `max_continues` fails with the reason `incomplete`; one whose provider session is missing or changed fails with `continuation_session_unavailable`.

A check step records `check_queued` with `data` field `step` (the check step ID) when it has to wait for a free check slot of its project; its event `step` is the workflow step index. A role step records `member_queued` with `data` fields `role` and `position` (one-based place among tasks waiting for the role) when every eligible member is busy, and `member_assigned` with `member`, `profile`, `provider` (empty when the member can use several; `model_selected` names the one that ran), `waited_ms`, and `skipped` when a member takes the step. `skipped` lists the eligible members passed over for a quota limit, each as `member` and `reason`; it includes the member that had the step when another one takes it over. Their event `step` is the workflow step index. A step's check repairs run on the same member without new events.

Steps on profiles with multiple models or providers record a durable `model_selected`
event with `member`, `profile`, `provider`, `model`, `strategy`, `reason` (`list_order`,
`least_tokens`, or `turn` for providers that rotate), and `skipped` (exhausted choices
in list order). A change after
quota exhaustion records `model_fallback` with `member`, `profile`, `from`,
`to`, `reason` (`quota_limit`), `scope` (`model`), and the old model's
`resume_at`. When another provider takes over, it also has `from_provider` and
`to_provider`, and its `scope` is `provider`. Both events use the workflow step index. If every model is
exhausted, the `paused` event includes `exhausted` (model names), the
chosen `model` when one exists, and the earliest `resume_at`.

Hub events have `task_id: null`. They are `config_published`, with `data.revision`; `hub_paused`, with `data.source` (`operator` or `recovery`) and `data.reason`; `hub_resumed` and `resume_forced`, with `data: {}`; and `token_created` and `token_revoked`, with `data.name`.

The agent observation kinds are `agent_message`, `agent_tool_call`, `agent_tool_result`, `agent_file_change`, `agent_usage`, `agent_error`, and `agent_session`. Their `data` contains `attempt_id` and `step_id` plus fields for the observation. `agent_note` has `data.text`, the note an agent wrote through `POST /agent/v1/notes`. `agent_followup` has `child_id` and `source`, and records a task that an agent step launched. `broker_call` records a tool call through the broker, with `acts` when the tool ran and can send, publish, pay or delete something.

| Kind | Additional data fields |
| --- | --- |
| `agent_message`, `agent_error` | `text` |
| `agent_tool_call`, `agent_tool_result` | `tool`, `call_id`, `text` |
| `agent_file_change` | `path`, `change` |
| `agent_usage` | `prompt_bytes`, `fix_attempt`, `continuation`, and `usage` with `known`, `tokens_in`, `tokens_out`, `tokens_cached`, `tokens_reasoning`, and `cost` (`known`, `micro_usd`); `prompt_bytes` leaves out the project instructions that Claude Code gets; `tokens_fresh`, the input tokens that no cache served, is present when the cache split is known |
| `agent_session` | `session_id` |

Empty strings are omitted. Agent payloads are limited to 4 KiB, with `truncated: true` when text or another field is shortened. Consecutive message chunks can share an event. Per attempt the feed keeps the first 500 observations, up to 100 additional tool calls, and up to 50 sampled observations from the rest. Observations wait while the store is busy. An `agent_error` with reason `events_lost` reports observations omitted by the feed limit or refused by the store. The payload includes the count in `lost_events` and a readable message in `text`. What the store refused is reported with the next successful batch. What the limit left out is reported once, after the attempt ends. The daemon retries a failed final notice write until it succeeds or the daemon stops. One usage event is recorded per agent invocation, including invocations without reported usage. Initial fix and continuation ordinals are zero; prompt bytes count the actual invocation prompt. Events correspond to step usage rows in invocation order within each task attempt and step. For Codex, absent or invalid input is unknown; absent or invalid cache counts leave the split unknown. Newly observed unknown cache counts are stored as null. Historical zero cache counts are ambiguous when the raw log is unavailable. Agent observations do not change task state.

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
 "actions":[{"step":3,"step_id":"notify","name":"send_notice","result":"done","decided_by":{"kind":"operator"},"output":"{\"id\":\"msg_42\"}",
             "attempts":[{"result":"failed","reason":"the server refused the request","decided_by":{"kind":"workflow"},"destination":"hooks.example.com","data":"{\"channel\":\"builds\"}"},
                         {"result":"done","decided_by":{"kind":"operator"},"destination":"hooks.example.com","data":"{\"channel\":\"releases\"}","corrected":true}]}],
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
- `steps` has one row per recorded agent step run, in execution order, so a step that reruns after a revision or repair appears again. `member` is the team member that ran the step as recorded with its usage (a step with a fixed profile keeps its recorded member), and `model` is the model of that invocation when the profile names one. `effort` is the reasoning effort the profile set, omitted when it left it to the agent. `waited_ms` is the time the step waited for a member, from `member_assigned`. Each placement is matched to the invocation that used it, by attempt and invocation order: a member is held for a step and its repairs, so the wait belongs to the first run after the placement, repairs on the held member show zero, and a revision (a new attempt) carries its own wait. A null token count is unknown, not zero.
- `checks` lists each project check that ended a step, in order. `result` is `failed` or `passed`. A failure has `exit_code`, `scope_result` and the failed packages and tests, and `repaired` is true when a completed repair followed it.
- `repairs` lists the automated repairs. `scope_result` is the classification of the failed check that triggered the repair. `state` is `completed`, `incomplete` while it runs, or `failed` when it started and the task ended without finishing it. A completed repair carries the `excerpt` of its handoff or report, cut at 2 KiB.
- `handoffs` has the output of completed steps outside the action history, cut at 2 KiB (`truncated: true` when it was). `kind` is `handoff` for a validated typed handoff and `report` for report text.
- `actions` covers action steps and tool steps that act outside the workspace. It is omitted when there is no recorded action history. Each entry identifies the workflow step by its zero-based `step`, its `step_id`, and the action or tool's `name`. Its latest `result` can be `done`, `failed`, `skipped`, `done_by_person` (a person confirmed it already happened), `pending`, or `uncertain` (a call may have acted but its outcome is unknown). A closed approval can leave the action `rejected`, `cancelled`, `expired`, or `superseded`. A pending action whose task ended is reported as `cancelled`. A `reason` is included when the audit supplies one, including a terminal tool failure at that step. `decided_by` identifies the recorded actor, including `workflow` for an automatic call.
- `output` is a JSON text preview of the latest recorded completion's output, such as a pull request URL. Credential fields and recognized secrets are redacted. An absent or empty object omits `output`. The preview is capped at 2 KiB and can be partial JSON when `output_truncated` is true.
- An action's `attempts` lists recorded starts in order, each with its result, any failure or uncertainty reason, and the actor who authorized the call. A skipped action can have zero starts. `destination` says where that call goes, cut at 200 bytes: the host of a webhook and never the rest of its address, the recipients of a mail, or the branch or pull request URL of a built-in action. It is omitted when the tool does not say it, such as a tool made of code, and for older events. `data` is a JSON text preview of the input at that start, with credential fields and recognized secrets redacted, also inside a text that holds JSON, such as the body of a webhook. It is capped at 2 KiB and can be partial JSON when `data_truncated` is true. `corrected: true` means that call used replacement data from an approval. Older events can supply input from a matching approval or failure. An older completion without a recorded outcome is `failed` when its output says so and the task's configuration has `on_failure: continue` for that step. Otherwise it is `done`, because `ok` and `error` are then fields that the tool returned. A start without recorded input omits `data`. Older skips and completions without an action name in the available evidence may be absent from this section.
- `task.handled` and `handled_note` appear once the operator marked a failed, interrupted, or cancelled task handled.
- `task.status` can also be `rejected`. The reason of a task that ended with no changes or incomplete work is in `task.reason`.
- `approvals` lists the gates the task reached with their final `state`, `revisions`, the reviewer's `feedback`, and the `reason` of a rejection, each cut at 2 KiB.
- `out_of_scope` collects the agent notes that start with `out_of_scope` (`source: note`) and the `out_of_scope` field of handoffs (`source: handoff`), each cut at 2 KiB.
- `totals` sums the task alone and `tree_totals` adds every task below it, however deep. A token total is null when no step reported that count. `revisions` counts requested changes.
- The size limit is checked against the final serialized report (children and choices included) and kept under 4 MiB so the client, which reads up to 8 MiB, can read it. Anything cut sets `truncated: true` on the root and on each task whose detail was cut; as a last step every excerpt is shortened to 256 bytes. When a tree is larger, the latest tasks keep their row and totals but drop their evidence and carry `detail_omitted: true`. If that is not enough, the root drops its evidence too, then the latest tasks leave `children` and are counted in the parent's `omitted_tasks`, and finally the root's `choices` lose their text and then their tail (`omitted_choices` counts them). Free text in a task row, brief and choice is cut at 2 KiB. A task nested 256 generations deep lists no children and reports `omitted_tasks`, the number of tasks below it that only the totals count.
- Check outcomes (`check_passed`) and the repair lifecycle are read from events, so a passing rerun appears. Reports read the current state schema (see [State](STATE.md)).

### Task logs

`GET /tasks/{id}/logs` returns `{"logs":[...]}`, the logs the task's steps wrote, in the order they were written (an empty list when the task has none or they were pruned). Each entry is `{step, round, repair?, kind, size, at}`: `step` is the step ID, `round` is 1 for the first run of a step and grows when the step runs again after a usage-limit pause, `repair` is the number of the repair attempt that wrote it and is omitted for the original run, `kind` is `agent`, `check`, `lint`, `deliver` or `setup`, `size` is in bytes, and `at` is when the log was last written. The log of a check's lint command has the step ID of the check plus `.lint`, and an implicit check has the step ID plus `.check`. The setup command of the project is no step: its log has `.setup`. The files themselves are named `<step>.log`, `<step>.<round>.log` from the second round, and live in `.fix-<n>/` for a repair; callers never name them.

`GET /tasks/{id}/logs?step=ID` returns the end of one log as `{step, round, repair?, kind, size, at, text, truncated}`. `size` is the size of the whole log. Without `round` and `repair` it reads the latest log of the step; `round=N` (from 1) and `repair=N` (from 0, the original run) pick another one. `tail=BYTES` (from 1) asks for fewer bytes than the bound of 64 KiB, which is also the default, and a larger value is cut to the bound. When the log is longer than that, `text` is the last bytes from the start of a line, so it can be shorter than `tail`; when one line is longer than the window it is cut inside that line, at the start of a character, and `truncated` is `true`. `round`, `repair` and `tail` need `step`; an unknown or repeated parameter, an empty `step`, or a value that is not a whole number in range returns `INVALID_REQUEST`. A task or step without a log, a pruned log, and a step ID that is not one of the task's logs return `NOT_FOUND`.

The daemon reads only the task's own artifacts directory and the `.fix-<n>` directories in it, and only regular files whose names it recognizes. It matches `step` against that listing and never builds a path from the request, and it skips and refuses symbolic links.

Text is returned as stored. The log of an agent step is the raw output of its provider, one JSON event per line, and the API does not turn it into readable text. A check or lint log is the plain output of the command. The log of a tool step, kind `tool`, has what the tool received, printed and returned, without its keys.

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
 "totals":[{"day":"2026-12-20","profile":"agent","provider":"codex","attempts":1,"unknown_attempts":0,"unknown_cost_attempts":1,"tokens_in":1200,"tokens_out":340,"tokens_cached":0,"tokens_reasoning":0,"cost_micro_usd":0,"duration_ms":4200}],
 "models":[{"day":"2026-12-20","provider":"codex","model":"","members":["coder"],"attempts":1,"unknown_attempts":0,"unknown_output_attempts":0,"unknown_cache_attempts":0,"unknown_cost_attempts":1,"tokens_in":1200,"tokens_out":340,"tokens_cached":0,"tokens_reasoning":0,"cost_micro_usd":0,"duration_ms":4200}]}
```

`attempt` is the 1-based position among the task's attempts. Usage rows are aggregated per `(task, attempt, member, profile, provider)`, so an attempt that used two members or profiles yields two rows. `member` is omitted for a step that named a profile directly. A `null` count or cost means the adapter did not report it, which is different from `0`. Totals group rows by UTC start day, profile, and provider and sum only the values that were reported. `unknown_attempts` counts rows with no token usage and `unknown_cost_attempts` counts rows with no cost, so a total of `0` with a nonzero unknown count means no data, not free. Within a single profile and provider, an attempt that ran several agent steps reports the sum of the steps that reported usage. Costs are millionths of a US dollar.

`models` groups the same stored step runs by UTC start day, provider, and model. A run that changes models contributes to the model it used, and a later run in the same task can belong to another day. An empty model means the provider default. `members` lists the distinct recorded member names, and `attempts` counts step runs in this section. The unknown counters count runs missing input, output, cached input or cost, respectively. Token and cost totals sum reported values. Cached tokens are part of input and reasoning tokens are part of output. Summing model rows gives the reported token and cost totals for the same step rows. The existing attempt totals use the earliest start in each attempt group, so the day or run count may differ for multi-step attempts. A current daemon returns an empty array when there are no rows. Older daemons omit the field, which the desktop bridge may forward as `null`.

### Work of the team

`GET /team/work?days=N` lists what each member did in the tasks that ended in the last `N` days, oldest first. `days` is optional, defaults to 30, and is capped at 90, with the same errors as `GET /usage`.

```json
{"days":30,"work":[{"task_id":"t_0009","title":"Add a workflow","workflow":"implement","status":"succeeded","finished_at":"2026-12-25T01:46:00Z",
 "member":"implementer","role":"Implementer","step_id":"implement","kind":"work","outcome":"accepted",
 "runs":[{"provider":"claude","model":"sonnet","n":2}],"rounds":2,"sent_back":{"review":1,"person":0,"rules":0},
 "checked":true,"check_failures":0,"reviews_sent_back":0,"person_decided":0,"person_disagreed":0,
 "duration_ms":12100,"cost_micro_usd":61000}]}
```

There is one row per task, member, and step; steps that name a profile directly have no member and no row. `kind` is `work`, `review` for a step that can send work back or that judges an approval, or `coordinate`. `outcome` is `accepted` when the task succeeded, and `not_accepted` when it was rejected or when it failed for the work of that step: its check failed, it changed nothing, or it never finished. Any other end, such as a cancelled task or a failed login, is `not_counted`.

`rounds` counts the times that the member finished the step; repairs after a failed check belong to their round. `sent_back` says who asked for another round: the reviewer, a person at an approval, or the approval policy. `check_failures` counts the checks that failed before the first that passed. For a reviewer, `reviews_sent_back` counts its reviews that asked for changes, `person_decided` the approvals that a person decided after it approved, and `person_disagreed` how many of those were not approved. `duration_ms` sums the runs and leaves out the waits. `cost_micro_usd` is `null` when any run did not report its cost. More than one entry in `runs` means that the task used several models. A task whose pinned configuration can no longer be read is left out.

### Storage retention

`GET /storage` summarizes per-attempt artifact files under the state directory.

```json
{"total_bytes":4096,"file_count":4,"eligible_bytes":3072,"protected_bytes":1024}
```

`POST /storage/prune` accepts `{"older_than":"720h","max_bytes":1048576,"dry_run":false}` (all fields optional; zero or omitted limits are not applied). It removes eligible artifact files and ephemeral stream events of `succeeded`, `failed`, `rejected`, and `cancelled` tasks older than `older_than` first, then the oldest remaining eligible items until bytes do not exceed `max_bytes`. Protected tasks (`queued`, `running`, `cancelling`, `awaiting_approval`, `ready`, `paused`, `waiting`, `interrupted`), unknown task directories, milestone events, the socket, lock, and workspaces are never modified. When ephemeral events are removed, the daemon records one summary `artifact_pruned` milestone event and runs `PRAGMA incremental_vacuum`.

```json
{"dry_run":false,"pruned":[{"task_id":"t_0001","path":"artifacts/t_0001/implement.log","size":1024,"sha256":"...","reason":"older_than"}],"pruned_bytes":1024,"pruned_count":1,"events_deleted":0,"remaining_bytes":3072}
```

Each deleted file records an `artifact_pruned` event on its task with `path` (relative to the state directory), `size`, `sha256` (computed before deletion), and `reason` (`"older_than"` or `"max_bytes"`). `events_deleted` reports the count of ephemeral stream event rows deleted (or matched when `dry_run` is `true`, leaving rows and events untouched). A duration that does not parse returns `INVALID_REQUEST`. A negative `older_than` or `max_bytes` returns `INPUT_INVALID`.

### Hub status

`GET /hub` returns one snapshot from the store. Like `GET /approvals`, it waits for the automatic gate decisions being taken, so `full` does not show one of them as waiting for a person.

```json
{"paused":false,"active_tasks":[],"max_slots":1,"queued":0,"revision":null,"held":[],"full":[]}
```

`paused` indicates that dispatch is suspended until resume. `active_tasks` lists the tasks that hold an execution slot (running or cancelling) in ascending slot order, and is `[]` when idle. `max_slots` is the number of slots the active configuration allows. A waiting approval does not hold a slot, and a queued task of another project can run while it waits. `queued` counts tasks in the `queued` state. A `paused` task is not counted and does not hold a slot. `revision` is the active configuration ID or `null` before the first publication.

`paused_by` and `paused_why` appear while `paused` is true: `operator` with the reason given to `POST /pause` (possibly empty), or `recovery` with the interrupted task.

`held` lists, by project name, each project whose queued tasks wait for its unreconciled interrupted tasks, as `{"project":"repo","tasks":["t_0003"],"next_actions":["goworker recover show t_0003","goworker recover retry t_0003","goworker recover keep t_0003","goworker recover discard t_0003"]}`; the actions inspect and reconcile the oldest one. It is `[]` when no project is held. Other projects go on unless `paused` is true.

`full` lists, by project name, each project whose tasks wait for a place because others take all of its `max_parallel`, as `{"project":"repo","max_parallel":3,"waiting":2,"tasks":["t_0003","t_0004","t_0005"],"awaiting_approval":["t_0003","t_0005"]}`. `waiting` counts the tasks that need a place to start: the queued ones, and those that go on after a person answered them. `tasks` lists the tasks that take a place, and `awaiting_approval` the ones of them that wait for an approval. It is `[]` when no task waits for a place in its project.

`retained` lists the interrupted tasks that hold no project but whose unsaved work waits in their workspace for a [recovery](#recovery) decision, such as `["t_0004"]`. It is absent when there are none.

`autonomy_paused` appears while [autonomy is paused](CONFIGURATION.md#autonomy-pause), as `{"by":"operator","why":"..."}`. The event feed records `autonomy_paused` with `by` and `why`, and `autonomy_resumed` with `by`, both with `task_id: null`. `start_approval` is `true` while the [start approval](CONFIGURATION.md#start-approval) is on, and the feed records `start_approval_on` and `start_approval_off`. `budget_exhausted` and `rail_blocked_admission` are described with [daily budgets](CONFIGURATION.md#daily-budgets) and [admission rails](CONFIGURATION.md#admission-rails).

### Pause and cancel mission

`POST /pause` is the operator's hand brake. It uses the same durable pause as an interruption: nothing new starts. A task that already runs keeps running and finishes, and tasks that wait for an approval or a quota reset keep their state; when one becomes ready it waits for resume. Submissions and trigger firings are still accepted and queue durably, so nothing is lost. The pause records a `hub_paused` event. Pausing a paused hub changes nothing and keeps the first reason. `POST /resume` lifts it and records `hub_resumed`. See [Recovery](#recovery) for when it refuses.

`POST /tasks/{id}/cancel?tree=true` cancels the task and all its non-terminal descendants in one call, parents first, so a coordinator stops before the tasks it launched. Tasks that finished or are already cancelling are left alone and not listed. Each cancellation is audited like a single cancel. A finished root with live descendants still cancels the descendants.

## Triggers

`GET /triggers` returns `{"triggers":[...]}`, sorted by ID. Each entry includes `id`, `source`, `project`, `workflow`, `paused`, `failures` (in a row), `failing` when that stopped the trigger and the [inbox](#inbox) lists it, and an `events` array with up to 20 recent trigger events, newest first. Schedule state can also include `cursor`, `pending`, `deferred` (the limit holding back the pending slot: `max_per_hour`, `max_per_day`, or `max_open`), `next_at` (the next time of the schedule), `next_poll_at`, `last_polled_at`, and `last_error` (one line of at most 300 bytes, kept until a slot is admitted).

`POST /triggers/{id}/fire` accepts events for triggers configured with `source: fire`. Its JSON body contains a required `request_id` and an optional `data` object. An unknown trigger returns `NOT_FOUND`. A trigger with another source, or a request ID that is not valid, returns `INPUT_INVALID`. Request IDs start with an ASCII letter or digit and may also contain dots, underscores, or hyphens. The full key `trig/<trigger-id>/<request-id>` is limited to 128 bytes. The `trig/` key prefix is reserved for trigger admissions. The response is the admitted task. Repeating a request ID with the same mapped inputs returns the original task with `deduplicated: true`, while different mapped inputs return `IDEMPOTENCY_CONFLICT`.

`POST /triggers/try` returns `{"items":[...]}`: the last 10 items that the source has, newest first, or the next 5 times of a schedule. `trigger` is a definition as the configuration writes it and need not be published; it is checked as a publication checks it, and an invalid one returns `CONFIG_INVALID`. With `workflow`, the definition of the workflow that it starts, that one need not be published either. Without `trigger`, `id` names a published trigger. Each item has `item` (its key), `title`, `by` and `at` when the source has them, `task_id` when the published trigger already started a task with it, and `starts`. One that starts a task has the `inputs` that the task would get. Any other has a `reason`: `conditions`, `invalid_inputs` or `paths_deny` with a `detail`, `sender_not_allowed` or `sender_not_verified` for a mail, `own_chain` for a task that the trigger itself led to, `pull_request`, `issue_closed` or `not_collaborator` for a label, or `own_delivery` for a commit that a task of a trigger delivered. A mail that is not accepted shows its sender and date, never its subject. `password` signs in to a mailbox that has none kept yet, and is not kept. A trial records no event and changes no state. A source that cannot be read returns `INPUT_INVALID` with the cause, and so does a `fire` trigger. A `webhook` trigger shows its `sample`.

`POST /triggers/{id}/start` starts a task now because a person asks for it. A schedule takes no `item` and starts at this minute. Any other source needs the `item` of one that `POST /triggers/try` lists for the published trigger, whether it meets the conditions or not. The pause, the limits and the rails still count, and an item that the trigger refuses for another reason, such as a mail whose sender was not verified, returns `INPUT_INVALID`. The response is the task. An item starts one task, whether the trigger or a person started it: a repeated start returns that task with `deduplicated: true`, and so does another start of a schedule in the same minute. The `trigger_admitted` event of a start by hand has the reason `by_hand`. A `fire` or `webhook` trigger returns `INPUT_INVALID`, because it starts with data. If the configuration changes while the source is read, it returns `CONFLICT` and starts nothing.

`POST /triggers/{id}/password` returns `{"accepted":true}` once the mail server accepted the password and the daemon wrote it to its private file; the next check of the mailbox comes at once. A password that the server refuses, a server that does not answer in 10 seconds, or a trigger with another source returns `INPUT_INVALID` and keeps what was there. No route returns the password.

`POST /triggers/{id}/key` takes no body and returns `{"key"}`. The key is written to a private file and no other route returns it. A trigger with another source returns `INPUT_INVALID`. A change records `webhook_key_created` with the `trigger_id`, never the key.

`GET /webhooks` returns `reach` (`computer`, `network` or `outside`, absent while webhooks are off), `port`, `listening`, `error` when the port could not be opened, `addresses` (the likeliest first), `certificate` (what senders of the network have to trust, in PEM), and `triggers`. Each trigger has `id`, `path` (what follows the address), `has_key`, and `refused_at` and `refused` for the last request turned down since the daemon started: `no_key`, `wrong_key`, `wrong_time`, `limit`, `paused` or `invalid`. The [webhooks](CONFIGURATION.md#webhooks) themselves are not served on the control socket.

The pause and resume routes take no body and return `{"accepted":true}`. Both routes persist the runtime setting and retain the schedule cursor and any pending slot. A change records `trigger_paused` or `trigger_resumed`; repeating the current setting records nothing. `trigger_resumed` with the reason `recovered` says that a trigger that was failing works again. Triggers use the same admission and task queue as direct submissions.

`trigger_fired`, `trigger_skipped`, `trigger_admitted`, `trigger_error`, `trigger_paused`, `trigger_resumed`, `webhook_key_created`, and `rail_blocked_admission` also appear in the global event feed. The event envelope has `task_id: null`, and `data` includes `trigger_id` and, where available, the item key (`item`) and its `title`: one line of at most 120 bytes that a person recognizes, such as the subject of a mail, or only the sender of one that was not verified. Admission events include the admitted task identifier inside `data`. Skips and errors carry a reason: `duplicate`, `sender_not_verified`, `own_chain`, the limit name for a deferral, `catch_up: skip` or `catch_up: once` for passed-over slots (one event names only the latest slot passed over, however many were missed), `schedule changed` for a dropped pending slot, `conditions` for an item that does not meet the [conditions](CONFIGURATION.md#triggers) of the trigger, or a bounded error message.

## Provider connections

`GET /team` returns `alternates`, each with `adapter` and `model`, and `adapter_strategy` when the profile has more than one provider. It returns `models` in profile order, and `model_strategy` when the profile has more than one model. `model` is the first configured model, or an empty string for the adapter default. `model_state` lists each named model with its observed quota state. `max_parallel` is 1 unless the member sets it.

`GET /providers` returns `checked_at` and a `providers` array ordered as codex, claude, antigravity, and fake. Each row contains `id`, `installed`, nullable `version`, `auth`, nullable `login_command`, `quota`, and `models` (named models in the active configuration, sorted by name). Each model entry includes `model` and the same quota fields as the provider. An adapter with named models shows available quota while any named model is available. When all are exhausted, the adapter shows the earliest reset. Available quota has only `state`; an active pause also has `exhausted_at`, `renews_at`, and `reason`. Times are UTC. Connection results are cached for 60 seconds; quota is read on each request. Model exhaustion is tracked in memory and relearned after a daemon restart: until a model is refused again, only pauses of tasks still waiting for a limit mark it exhausted. `refresh=1` requests a fresh connection check, subject to a five-second cooldown. Other query parameters are rejected. Responses have `Cache-Control: no-store`.

## Provider model catalogs

`GET /models` returns a `providers` array in Codex, Claude, Antigravity order.
Use `GET /models/{provider}` for a single row. Unknown provider IDs return
`INVALID_REQUEST`. The built-in `fake` provider returns `unsupported` when
requested directly.

Each row has `id`, `state`, UTC `checked_at` and a `models` array. A model
has `id` and `name`, and may include `description`,
`supported_reasoning_levels` (entries with `effort` and optional `description`)
and `default_reasoning_level`. Codex models marked hidden are omitted.
An `ok` row contains the catalog. Other states have an empty array and describe
the failure: `not_installed`, `signed_out`, `timed_out`, `too_large`,
`empty`, `invalid_output`, `unavailable` or `unsupported`. Raw CLI output
and account details are excluded.

The daemon caches successful readings for five minutes and failures for 30
seconds, then reads again on demand. Pass `?refresh=1` to bypass the cache.
Concurrent requests for the same provider share its in-flight read. Other query
parameters are rejected. Responses have `Cache-Control: no-store`.

## Provider usage limits

`GET /limits` returns a `providers` array ordered as Codex, Claude and Antigravity. Each row has `id`, `state` and `windows`, plus `read_at` for a successful reading and `plan` when reported. Each window has `group` (empty for the default group), `minutes` (zero for an unknown duration), `used_percent` (0 to 100, rounded to one decimal place), and `resets_at` when known. Times are UTC and windows whose reset time has passed are omitted.

The states are `ok`, `not_installed`, `signed_out`, `unsupported` and `unreadable`. If a reading fails, `unreadable` can still carry the last good windows and their original `read_at`. An uninstalled or signed-out CLI has no windows. Claude Code needs version 2.1.358 or later. If Claude fails to confirm it ran usage locally with zero turns, the daemon reports it as unsupported until restart.

The daemon asks the signed-in CLIs for usage without starting a model request. It keeps good readings in memory for five minutes and retries failed readings after 30 seconds. `?refresh=1` requests a refresh after a 30-second cooldown. A request waits for the first report. Later requests return the last report while any update runs in the background. The desktop API forwards the same route. Responses from the daemon have `Cache-Control: no-store`.
