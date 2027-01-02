# Configuration

This document defines the operator manifest, the task request, and the publish and submit rules.

## Common changes

`goworker init` and the window write a complete configuration, so you rarely start from nothing. Edit `goworker.yaml` and run `goworker config apply goworker.yaml`, or use the **Team** and **Workflows** tabs. These are the usual changes:

| To | Write |
| --- | --- |
| Decide on every change yourself | `rails: {approval: {policy: always}}` at the top level |
| Choose a model | `model: sonnet` in a profile |
| Choose how hard the model thinks | `effort: high` in a profile |
| Install the dependencies of the project | `setup: {argv: [npm, ci], timeout: 10m}` in the project |
| Change the tests that run | `check: {argv: ["make", "test"], timeout: 10m}` in the project |
| Add a project | Another entry in `projects`, and its name in the `projects` list of each workflow it uses |
| Work on more tasks at once | Raise `max_slots` and the `max_parallel` of the project and of the team member |

You can also [change one thing at a time from the terminal](#changing-it-from-the-terminal), without a file. The rest of this page is the reference.

## Changing it from the terminal

These commands change the published configuration, as the window does. Each one reads it, makes the change, checks the whole result and publishes it. When something is not valid, nothing changes and the error says where it is. A team can start this way, without a `goworker.yaml`:

```sh
goworker projects add ~/code/shop                                       # a Git repository; its language gives the tests
goworker team add ana role=Implementer provider=claude access=edit
goworker team add leo role=Reviewer provider=codex
goworker workflows add --template make-and-review                       # with whoever fits each step
goworker triggers add nightly source=schedule cron="0 3 * * *" workflow=make-and-review inputs.task="Update the dependencies."
```

| Command | Changes |
| --- | --- |
| `goworker team add\|set\|remove NAME` | A member with its profile. `add` needs `role=` and `provider=`, and `--like MEMBER` copies one. `team show NAME` prints all its fields. `remove` refuses while a step names the profile of the member. |
| `goworker workflows add\|set\|remove NAME`, `rename NAME NEW` | A workflow. `workflows templates` lists the ones that are ready, and `--template` adds one; `--by MEMBER` gives all its steps to one member. A new workflow runs on every project unless `projects=` says which. |
| `goworker triggers add\|set\|remove ID` | A [trigger](#triggers). `workflow=` and `inputs.NAME=` say what it starts. |
| `goworker projects add FOLDER [NAME]`, `set\|remove NAME` | A project. Every workflow can run on a new one. `check=COMMAND` and `setup=COMMAND` change its commands. |
| `goworker connections add KIND [NAME]`, `set\|remove\|try NAME` | Mail, webhooks and [MCP servers](#tools). `connections kinds` lists the usual ones and what each needs. |
| `goworker skills add FOLDER`, `remove NAME` | A skill, from a folder with a `SKILL.md`. |
| `goworker config set FIELD=VALUE...` | Any other field, such as `max_slots=2` or `rails.approval.policy=always`. |

A change is `FIELD=VALUE`, with the field names of this page:

- A dot goes inside: `steps.review.prompt="..."`. In a list, use the `id` or the `name` of the item, or its position from 0. A name that is not there adds an item.
- In a list, `FIELD=a,b` sets it, `FIELD+=c` adds and `FIELD-=a` takes out. On a list of steps, `steps=implement,review` puts them in that order.
- `FIELD=` removes the field.
- `FIELD=-` reads the value from standard input, for long texts.
- A value in brackets is YAML, as in `steps+='{id: merge, type: action, action: merge}'`.
- A step with a `role` or a `profile` and no `type` is an agent step. An input `inputs.NAME=string` takes up to 8000 bytes until you change its `max_bytes`.

Every command takes `--dry-run`, which shows what would change and publishes nothing, `--yes`, which accepts [what the change lets run](#publishing), and `--repin`. On a terminal they ask in place of needing `--yes`. `--file FILE` reads the whole definition in YAML or JSON, which is what `show` prints, so you can copy, edit and put back.

**Keys.** `connections add` asks for the key without showing it, or reads it from standard input: `goworker connections add github --to ana < key.txt`. The daemon tries the connection first and keeps the key apart from the configuration. `--key` gives a new one, or one to a kind that can go without it. Members get only the tools that say that they change nothing, until you choose with `expose=`. Adding a webhook does not try it, because a trial is a message that people read: use `connections try NAME`.

If you keep a `goworker.yaml`, know that `config apply` publishes the file as it is, without what you changed this way. `goworker config show` prints what is published.

## Sharing a setup

**Settings → Share your setup** saves the whole configuration in one file, for a teammate or for another computer. It has the team, the workflows, the tools that are on, the skills, the rules and the triggers. It does not have keys, mail accounts, project folders, paths of programs, webhooks, or triggers that read a mailbox or take requests.

Who opens it, in **Settings** or in the first run, sees everything it brings before accepting. The window asks for:

- the folder of each project. One without a folder stays out;
- the mail accounts and the keys that the tools need. They go to the daemon and not to the configuration;
- a yes to the code and the commands, because they run with the permissions of that person.

On top of an existing team, it adds what is new and keeps what has the same name, unless the person chooses the ones of the file. The rules, limits and triggers that were there do not change. The triggers of the file stay out unless the person turns them on.

Texts, addresses and arguments go as they are, so look at them before you give the file to someone. From the terminal, share a [manifest](#manifest) instead.

## Three contracts

1. **Manifest** (operator, published with `config apply`). Executables, projects, profiles, workflows, approvals, and triggers. Versioned with `apiVersion: goworker/v1`, independent of the binary version.
2. **Task request** (`submit`). A workflow name, a project, inputs, and an optional key.
3. **Admission metadata** (daemon). Pinned revision, assigned task ID, and FIFO `seq`.

## Manifest

### Decoding rules

- YAML and JSON decode into the same strict Go model.
- Unknown keys are rejected. Duplicate keys are rejected, including duplicate map keys.
- YAML anchors, aliases, merge keys, explicit tags, and several documents in one file are rejected (`UNSUPPORTED_YAML`). So are map keys that are not plain strings and scalars that are not strings, booleans, integers, or null, such as floats and timestamps.
- A manifest file ends in `.yaml`, `.yml`, or `.json` and is at most 1 MiB. The text must be valid UTF-8. Nesting is at most 32 levels deep.
- A manifest may contain only `apiVersion: goworker/v1`. You can add projects, members and workflows later. When `projects` has no entries, each workflow can have an empty `projects` list. Tasks and triggers need a connected project. Once the configuration declares a project, every workflow must list at least one.
- Map keys are IDs for projects, profiles, workflows, and triggers. Input names, output field names, and step IDs are IDs too, and step IDs are unique within a workflow. An ID matches `^[A-Za-z0-9][A-Za-z0-9_.-]{0,63}$`.
- References may point only to earlier steps.
- Comments and key order do not affect the digest.
- Each of `projects`, `profiles`, `workflows`, `skills`, `triggers`, and `team` has at most 128 entries. A workflow has at most 64 steps and 64 inputs, an `output` at most 64 fields, and an `enum` at most 256 values.
- Durations use Go syntax and are at least `1s`, except `retention.max_age`, which can be `0`. Profile, check, lint, and wake `batch` durations are at most `24h`. Other maximums are in the sections below.

### Top-level keys

| Key | Required | Meaning |
| --- | --- | --- |
| `apiVersion` | yes | Must be `goworker/v1`. |
| `language` | no | Set `en` or `es` to require English or Spanish for agent replies, summaries, and reports. If omitted or empty, the prompt asks agents to write in the language of the task request, regardless of the language of the workflow step instructions. Changing this setting needs no authority confirmation. |
| `executables` | no | Optional absolute path overrides, keyed by adapter: `codex`, `claude`, and `antigravity`. |
| `tools` | no | Tool definitions recorded with the revision. |
| `skills` | no | Named skill folders recorded with the revision. |
| `max_slots` | no | Global dispatch slot limit, from 1 to 64. Defaults to 1. |
| `keep_awake` | no | Boolean, defaults to `true`. On macOS the daemon holds a power assertion (`caffeinate -i`) while a task holds a slot or work is queued with dispatch enabled, so the Mac does not sleep from idleness, and releases it when idle. Work waiting only for approval, quota renewal, or operator intervention allows sleep. The display can still sleep, and closing a laptop lid can still suspend the machine. Set `false` to opt out. Other systems ignore it. Changing it needs no authority confirmation. |
| `projects` | no | Map from project ID to project settings. |
| `profiles` | for agent steps | Map from profile ID to agent profile. |
| `team` | no | Map from member name to `{profile, role, description, max_parallel}`. Members of roles used by workflow steps contribute to workflow authority. |
| `workflows` | no | Map from workflow name to project, input, and step definitions. |
| `rails` | no | Guardrails for every workflow. See [Rails](#rails). |
| `approvals` | no | `timeout` for pending approvals, an alias of `rails.approval.timeout`. See [`approvals`](#approvals). |
| `triggers` | no | Map from trigger ID to a workflow launch on a schedule, on commits to a branch, on a GitHub label, on a pull request, on a mail, or when a person or another program asks. |
| `webhooks` | no | Who can reach the `webhook` triggers: `{reach, port, public_url}`. Without it nothing listens. See [Webhooks](#webhooks). |
| `retention` | no | `{max_age, max_bytes}` limits for the automatic prune of old run data. See [Retention](#retention). |

### Triggers

To connect one for the first time, follow [Connect a trigger, step by step](TRIGGERS.md). This section is the reference.

Use **+ Trigger** in the workflow graph to set up a schedule, commits, GitHub labels, pull requests, mail, the end of other workflows or requests from other programs. A workflow can have several triggers. The **Triggers** overview in **Workflows** shows their status and history and opens the owning workflow for edits. Each trigger names a `project` and a `target.workflow` that is allowed on that project. The target's `inputs` map assigns a template string to each mapped workflow input. Required inputs need a mapping, and each template is at most 64 KiB. Validation parses the templates, renders a sample, and checks the resulting input values against the workflow.

```yaml
triggers:
  weekday-review:
    source: schedule
    project: sandbox
    cron: "0 9 * * 1-5"
    timezone: America/Montevideo
    catch_up: once
    target:
      workflow: review
      inputs:
        brief: "Review changes for {{.local_slot}}"
    limits: {max_per_hour: 1, max_per_day: 2, max_open: 1}
  new-commits:
    source: git
    project: sandbox
    branch: develop
    target:
      workflow: review
      inputs:
        brief: "Review {{.previous}}..{{.commit}} on {{.branch}}: {{.title}}"
    limits: {max_per_hour: 4}
  labeled-issues:
    source: github
    project: sandbox
    repository: octo/widgets
    label: goworker
    target:
      workflow: review
      inputs:
        brief: "Issue #{{.number}}: {{.title}}\n{{.body}}"
  incoming-pulls:
    source: pull_request
    project: sandbox
    repository: octo/widgets
    branch: main
    target:
      workflow: review-pr
      inputs:
        pull_request: "{{.number}}"
        summary: "{{.title}}"
  review-request:
    source: fire
    project: sandbox
    sample: {title: "Review recent changes"}
    target:
      workflow: review
      inputs:
        brief: "{{.data.title}}"
```

- `schedule` uses five numeric cron fields in minute, hour, day of month, month, and weekday order. The fields support `*`, comma-separated lists, inclusive ranges, and steps such as `*/15`. Sunday is 0 or 7. When both day fields are restricted, either can match. `timezone` defaults to `UTC` and accepts IANA names. Templates can use `.slot` for the UTC timestamp and `.local_slot` for the scheduled time with its local offset. Repeated local times at a daylight-saving transition have distinct UTC keys. A local time skipped by a daylight-saving gap does not fire that day. Publication rejects a cron with no slot in the next 5 years, such as `0 0 31 2 *`. The timezone database is built in, so IANA names resolve on hosts without one.
- Schedules start with the next minute after publication. `catch_up: skip` (the default) considers the current minute and discards earlier missed slots. `once` takes the most recent due slot and `all` replays due slots in order. Under `skip` and `once`, one `trigger_skipped` event names the latest slot passed over. A slot already deferred by a limit stays pending in every mode. Changing the cron or timezone restarts the schedule from the next minute and records a skip for a pending slot it drops.
- `git` looks at the local `branch` of the project once a minute and starts the workflow when it has new commits. Commits that arrive together, as in a pull or a merge, start one task. The first successful poll records the current branch tip. Later polls start tasks for commits that reach the branch after that baseline. The trigger does not fetch: work that others push counts once you pull it. Templates can use `.branch`, `.commit` (the newest one), `.previous` (the last one handled), `.count` (at most 100; a merge counts as one), and the `.title`, `.message` (cut to 16 KiB) and `.author` of the newest. What GoWorkerAI delivers to the branch for a task that a trigger started does not count, so a trigger never feeds itself. Moving the branch back starts nothing. A commit message can be written by anyone whose work you pull: treat it as untrusted input. `cron`, `timezone`, `catch_up`, `sample`, `repository`, and `label` are not allowed. Changing `branch` starts from the commit that the new one has.
- `conditions` decide which commits, issues, mail or tasks that ended start a task. GoWorkerAI checks them itself, without an agent, so what does not meet them spends nothing: it records one `trigger_skipped` event with the reason `conditions` and goes on. They work with `git`, `github`, `pull_request`, `mail` and `workflow`:

  ```yaml
      conditions:
        match: any
        rules:
          - {field: files, is: starts_with, value: docs/}
          - {field: title, is: contains, value: release}
  ```

  `match` is `all` (the default) or `any`. A rule compares a `field` with a `value` of at most 512 bytes and ignores case. `is` takes `contains`, `equals`, `starts_with` and `ends_with`, and each one with `not_` in front. There can be 10 rules. The fields of `git` are `title`, `message`, `author` and `files`, the paths that the commit changes; one path that fits is enough, and a `not_` rule wants none. The fields of `github` are `title`, `body` and `author`, those of `pull_request` are the same and `branch`, the one that it comes from, those of `mail` are `subject`, `body` and `from`, and those of `workflow` are `title`, `result` and `status`. When commits arrive together, one that meets the conditions is enough, and `.title`, `.message` and `.author` are its own. Changing or removing conditions requires `config apply --yes`; adding them does not.
- `github` polls the label events of `repository` (`OWNER/NAME`) once a minute and starts the workflow when a user with write or admin permission puts `label` (1 to 100 characters) on an open issue, which includes opening the issue with that label. The label match ignores case. Events from users without write access, closed issues, pull requests, and other labels are passed over silently. Only events strictly after the publication timestamp count, including later events in the same minute. Each event starts one task, so removing and adding the label again starts another. Use `limits` to bound that. An initial cursor saved by an older version that recorded only the minute still skips that entire minute. The source only reads: it never comments on, labels, or closes an issue. It reads through the `gh` command line, so run `gh auth login` for the account that runs the daemon. The manifest holds no token. A failed read keeps the trigger retrying with a backoff and shows in `last_error`. After 10 failures in a row, a trigger of any source shows in the [inbox](API.md#inbox). Templates can use `.repository`, `.number`, `.title` (cut to 512 bytes), `.body` (cut to 16 KiB), `.url`, `.author` (who opened the issue), and `.actor` (who added the label). The issue title and body can be written by anyone who can open issues. Adding the label is the collaborator's decision to run the workflow on that text. Treat them as untrusted input in the prompt and keep the workflow's rails and approval gate. `cron`, `timezone`, `catch_up`, and `sample` are not allowed. Changing `repository` or `label` starts a new publication cutoff.
- `pull_request` polls `repository` (`OWNER/NAME`) once a minute, through `gh` as `github` does, and starts the workflow when a pull request that asks to go into `branch` opens. A draft does not count until it is ready for review; with `drafts: true` it counts when it opens. Only pull requests of authors with write or admin permission count, because anyone can open one: one of another author, or a draft, is passed over with a `trigger_skipped` event. The opening or ready-for-review event must be strictly after the publication timestamp, including later events in the same minute. Each pull request starts one task: its new commits do not start another. Templates can use `.repository`, `.number`, `.title` (cut to 512 bytes), `.body` (cut to 16 KiB), `.url`, `.author`, `.branch` (the one it comes from), `.base` (the one it goes into), and `.commit` (its last one). To give the task the changes of the pull request, use a workflow with [`starts_from`](#starting-from-a-branch-or-a-pull-request). `cron`, `timezone`, `catch_up`, `sample`, and `label` are not allowed. Changing `repository` or `branch` starts a new publication cutoff.
- `mail` looks at a folder of a mailbox once a minute, over an encrypted IMAP connection, and starts the workflow for each mail that arrives from an allowed sender:

  ```yaml
      source: mail
      mail:
        address: bot@gmail.com
        from: [ana@example.com]
  ```

  `from` lists 1 to 20 addresses. A mail counts only if the mail server verified its sender with DMARC or with a DKIM signature of the same domain, because anyone can write any address in a mail. One that names an allowed sender without that is passed over with a `trigger_skipped` event and the reason `sender_not_verified`. Mail from anyone else is passed over silently. In Gmail, what the account sends to itself counts too. The first successful poll records the newest message already in the folder. Subsequent polls consider mail that arrives after that baseline. The trigger only reads: it does not mark, move, or answer anything.

  Gmail and iCloud need nothing else. For another provider, set `server` (a host name, port 993 by default) and `verifier`, the name that its `Authentication-Results` headers start with, which you can see in the source of a mail you received. `folder` is `INBOX` by default; in Gmail, a label is a folder. Templates can use `.subject` (cut to 512 bytes), `.body` (the plain text or, without one, what the HTML says, with a line per block and the address of each short link; cut to 16 KiB), `.from`, and `.date`. Attachments are ignored. Treat the text as untrusted input. `cron`, `timezone`, `catch_up`, `sample`, `repository`, `branch`, and `label` are not allowed. Changing anything in `mail` requires `config apply --yes`. Changing `address`, `server` or `folder` starts from the newest mail that the new one has.

  The password is not part of the configuration. Create an app password at your provider, which Gmail and iCloud call that and Outlook.com no longer offers, and give it once in the window or with `goworker triggers password ID`, which asks for it without showing it or reads it from standard input. GoWorkerAI signs in first and keeps the password only if it works. See [Mail passwords](SECURITY.md#mail-passwords).
- `workflow` starts when a task of another workflow ends in the same project, so one flow follows another:

  ```yaml
    notes-after-release:
      source: workflow
      project: sandbox
      after: release
      outcome: succeeded
      target:
        workflow: notes
        inputs:
          brief: "Write the notes of {{.inputs.version}}: {{.result}}"
  ```

  `after` names a workflow that is allowed on the project. `outcome` is `succeeded` (the default), `failed`, which includes the work that a person rejected, or `any` of these. A task that is cancelled, or interrupted and waiting for you, starts nothing. Only tasks that end after publication count, each one once, also when they end while the daemon is off. The next task starts within a second. When the work of a task goes into a branch by an [automatic delivery](#delivery-into-a-branch), the trigger waits until it is there, or until the delivery fails.

  Templates can use `.task` (its ID), `.workflow`, `.status` (`succeeded`, `failed` or `rejected`), `.reason` (why it failed, empty on success), `.title`, `.result` (the last completed agent step's answer, cut to 16 KiB), `.branch` and `.commit` (where its work is, empty if it left none), and `.inputs.NAME` for each input of that workflow, empty if the task did not have it. The result comes from an agent that may have read untrusted text: treat it as untrusted input too.

  Workflows that would start each other in a circle are refused at publication. If an agent of a task that the trigger started launches the first workflow again, its end is passed over with the reason `own_chain`. So a chain always ends. `cron`, `timezone`, `catch_up`, `sample`, `repository`, `branch`, `label` and `mail` are not allowed. Changing `after` or `outcome` starts from the tasks that end later.
- `webhook` starts the workflow when another program sends a request with the key of the trigger. It needs [`webhooks`](#webhooks), which decides who can reach it, and `max_per_hour` or `max_per_day`, so that whoever gets the key cannot spend without end:

  ```yaml
    support:
      source: webhook
      project: sandbox
      limits:
        max_per_day: 20
      sample:
        title: "The invoice shows the wrong date"
      target:
        workflow: review
        inputs:
          brief: "{{.data.title}}\n\n{{.text}}"
  ```

  Templates can use `.data` (the fields of a JSON object or of a form), `.text` (the whole body, up to 1 MiB) and `.event` (what GitHub says happened, such as `issues`). `sample` is a representative body, needed when a template reads fields of `.data`. `conditions` can use `text` and `event`. `cron`, `timezone`, `catch_up`, `repository`, `branch`, `label` and `mail` are not allowed. Whoever has the key writes the text, and it may repeat what others wrote: treat it as untrusted input.
- `fire` takes a manual request with a stable `request_id` and optional JSON object `data`. Templates can access `.request_id` and fields such as `.data.title`. Absent `data` and `"data": null` both give an empty object. Supply `sample` with representative data when templates read payload fields. The sample defaults to an empty object.
- Mappings use Go text templates. Strings are cut to their input's `max_bytes` on a UTF-8 boundary with a truncation marker. Use `{{.data.title | trunc 80}}` for an explicit byte limit. Integer and boolean inputs must render as decimal integers or `true`/`false`, and decimal inputs as numbers such as `1000.50`.
- `max_per_hour` and `max_per_day` count admitted tasks in rolling 1-hour and 24-hour windows. `max_open` counts all non-terminal tasks from the trigger, including queued tasks. Omitted limits and zero are unlimited, and negative limits are rejected. A limited schedule retries its pending slot every minute and keeps its cursor; it records one `trigger_skipped` event naming the limit when the deferral starts, and `deferred` in the trigger state shows the limit until the slot is admitted. A limited manual request can be retried with the same ID.
- A slot whose rendered inputs fail validation can never be admitted, so it records `trigger_error` and the schedule moves on. A transient admission or store error keeps the slot pending and retries it with a backoff that grows to 30 minutes. Error reasons and `last_error` are one line of at most 300 bytes and name the input and the problem, not input values.
- Adding a trigger, changing its source, schedule, or target, increasing catch-up, or raising a limit requires `config apply --yes`. Runtime pause survives a daemon restart and records `trigger_paused` or `trigger_resumed`. Pausing keeps the cursor and any pending slot and stops admission. Removing a trigger deletes its runtime state, so adding it back later starts unpaused with a fresh schedule. Resuming applies the configured catch-up mode to slots missed during the pause. To stop every trigger at once, see [autonomy pause](#autonomy-pause).

Before you save a trigger in the window, **Try it** shows what it would do with the last 10 commits, labels or mails, or its next 5 times: which ones start a task, with which text, and why the others do not. It reads the real source, starts no task, calls no agent and keeps nothing. `goworker triggers try ID` does the same for a published trigger. It evaluates recent items independently of the polling cursor or publication cutoff. It leaves out the limits, which depend on the tasks of that moment, and shows each commit as if it had arrived alone.

To start one yourself, press **Start it now** in the card of a schedule, or **Run with…** in the card of any other trigger and choose one of its last commits, issues or mails, even one that does not meet the conditions or arrived before the trigger. `goworker triggers start ID [ITEM]` does the same, with an `item` that `goworker triggers try ID` lists. Its limits still count, and an item starts one task, whether the trigger or you started it.

Use `goworker triggers list` for runtime state, `goworker triggers log [ID]` for recent events, and `goworker triggers pause ID` or `goworker triggers resume ID` to control admission. To fire a manual trigger, use `goworker triggers fire ID --request-id REQUEST [--input FILE|-]`. The input file contains the event data object. `goworker triggers run` is an alias for `fire`. See the [control socket routes](API.md#triggers).

### Webhooks

A `webhook` trigger waits for a request of another program: a script, Shortcuts, n8n, a form, GitHub. The daemon listens only while the configuration has this section, and opening it to more senders needs `config apply --yes`:

```yaml
webhooks:
  reach: computer
```

| `reach` | Who can send | How |
| --- | --- | --- |
| `computer` | Programs of this computer. | `http://127.0.0.1:8765` |
| `network` | Also other devices of your private network. A sender from any other address is dropped, even if your router forwards the port. | `https://`, with a certificate that the daemon makes. Each sender has to trust it once. |
| `outside` | Also programs on the internet, through a tunnel that you run. | The `https://` address of the tunnel, which goes in `public_url`. |

The window sets this up in **Settings**, **Requests from other programs**. **Connect** in the card of the trigger gives the address, the key and the certificate.

- `port` is 8765 by default and can be 1024 to 65535. If another program has it, `goworker triggers webhooks` says so and the daemon keeps trying.
- `public_url` is only for `outside`, and required there: `https://` and a host, without a path. The daemon opens no router port and starts no tunnel. With [Tailscale Funnel](https://tailscale.com/kb/1223/funnel), `tailscale funnel 8765` prints an address that stays the same, and only your computer can decrypt what arrives. `cloudflared tunnel --url http://localhost:8765` needs no account, but its address changes each time and Cloudflare can read what passes. Any tunnel to `127.0.0.1` works if it keeps the `Host` of the request.
- With Tailscale, `network` answers at the IPv6 address of the computer, which starts with `fd7a:115c:a1e0:`, and not at the IPv4 one, which starts with `100.`. Internet providers use that range too, so an address in it may belong to a stranger. If a device has only IPv4, choose `outside` and run `tailscale serve 8765` in place of `tailscale funnel 8765`: the address that it prints works only inside your Tailscale network, and needs no certificate from here.
- In a container, `network` is what lets the host in. Publish the port too.

Each trigger has its own address, `/hooks/ID`, and its own key. `goworker triggers key ID` makes the key and shows it once; run it again to replace a key that leaked, which ends the old one at once. `goworker triggers webhooks` prints the addresses, the certificate, which triggers have a key, and why the last request of each was refused.

```bash
curl http://127.0.0.1:8765/hooks/support \
  -H "Authorization: Bearer $KEY" \
  -H "Idempotency-Key: ticket-7" \
  --json '{"title":"The invoice shows the wrong date"}'
```

A sender proves in one of three ways that it has the key:

- `Authorization: Bearer KEY`. A repeated `Idempotency-Key` starts nothing new, so a sender can try again after a cut. Without one, each request starts a task.
- The signature of [Standard Webhooks](https://www.standardwebhooks.com). The key does not travel, the request counts for 5 minutes, and each `webhook-id` starts one task.
- `X-Hub-Signature-256`, as GitHub sends it. Paste the key as the secret of the webhook and choose the content type `application/json`. The key does not travel, and the same body starts one task.

The answer comes once the task is stored:

| Status | Meaning |
| --- | --- |
| 202 | Accepted. `duplicate` says that it had started before. A request that does not meet the `conditions` also gets this answer; the history of the trigger says it. |
| 400, 413, 422 | The body cannot be read, is larger than 1 MiB, or lacks what the workflow needs. |
| 401 | Wrong key, or no trigger with a key at that address. |
| 409 | That `Idempotency-Key` belongs to another request, or the rails refuse the task. |
| 421 | The request asks for an address that is not one of this computer for that `reach`. |
| 429, 503 | A limit, or the trigger is paused. `Retry-After` says when to send it again: the daemon keeps nothing for later. |

### Tools

The manifest records tool definitions and profile grants. Granted hub, script, code, mail, webhook, and brokered MCP tools are exposed through `goworker agent` and its MCP shim. Supported provider CLIs receive the configuration for granted direct MCP servers. Changes to definitions or grants change workflow authority. A running task stops for a repin before a step whose profile is granted a changed tool.

```yaml
tools:
  - name: task.status
    kind: hub
  - name: inspect
    kind: script
    argv: [/usr/bin/printf, "%s"]
    input_schema: {type: object, properties: {text: {type: string, maxLength: 100}}, required: [text], additionalProperties: false}
    timeout: 30s
    effect: false
    env: {TOKEN: "env:SOURCE_TOKEN"}
  - name: server
    kind: mcp
    command: /usr/bin/example-server
    args: [serve]
    protocol_version: "2025-03-26"
    mode: brokered
    expose: [read]
    effect: false
profiles:
  reviewer:
    adapter: fake
    tools: [task.status, inspect, server.*, server.read]
```

Names contain lowercase letters, digits, `_`, `.` or `-`, up to 64 characters, and are unique. Hub names are `task.submit`, `task.status`, and `task.note`. `task.status` and `task.note` run when granted. `task.submit` is refused, even when granted, unless its definition lists `workflows` (see [Launching tasks from an agent](#launching-tasks-from-an-agent)).

Scripts require an absolute executable, an object input schema, and an explicit `effect`. The timeout defaults to 30 seconds, is at least 1 second, and cannot exceed 10 minutes. Schemas support `type` (object, string, number, integer, boolean, array), `properties`, `required`, `additionalProperties: false`, `enum`, `items`, and `maxLength`. Other keywords are rejected. Environment values must be `env:VAR` references, or `secret:NAME` for a [secret](#secrets-of-tools) that the daemon keeps. Publishing refuses `GOWORKER_STATE_DIR` and `GOWORKER_OPERATOR_TOKEN_FILE` both as a name and as a source. A revision published before that rule stays loadable, and the tool runs without those entries.

MCP servers require an absolute `command` or a `url`, a protocol version, `brokered` or `direct` mode, nonempty `expose`, and an explicit `effect`. A brokered server must reply with newline-delimited JSON-RPC messages of at most 4 MiB each. A longer message fails the call and stops the server, and the next call starts it again.

A server with a `url` is remote and speaks streamable HTTP. The address must use `https`, or `http` on this computer, and the server must be `brokered`. `credential`, a `secret:NAME` or `env:VAR` reference, is sent as a bearer token. Redirects are not followed. Servers that only accept a sign-in with the browser (OAuth) are not supported.

`effect: false` lets the agents call the tool without asking anyone. A tool with `effect: true` is refused.

A tool of kind `mail` sends plain text mails:

```yaml
tools:
  - name: mail
    kind: mail
    address: team@example.com
    server: smtp.example.com:465
    credential: secret:mail
    recipients: [me@example.com, "@example.org"]
    effect: false
```

The agent gives `to`, `subject` and `body`. A mail to anyone outside `recipients`, which lists 1 to 50 addresses or `@domain` for all of one, is refused, and a step sends at most 10. The connection is encrypted from the start at port 465, and with STARTTLS at any other. The daemon sends it, so the profile needs no `network`.

A tool of kind `webhook` sends to the address that another program gives you, such as Slack, Discord, n8n or Zapier:

```yaml
tools:
  - name: webhook
    kind: webhook
    description: Tells the team in Slack that a version is out.
    credential: secret:webhook
    effect: false
```

Whoever has that address can use it, so `credential` references it and the configuration never has it: `goworker secrets set webhook` asks for it. It starts with `https://`, or with `http://` for a program of your own network. The agent reads `description`, of at most 500 bytes, and gives `body`. A JSON object or list travels as it is, and any other text as `{"text": "…"}`, or `{"content": "…"}` for Discord. An answer that is not 2xx is a failure, which the agent reads with what the receiver said. Redirects are not followed, and a step sends at most 10 times. The daemon sends it, so the profile needs no `network`. To receive requests, use a [webhook trigger](#webhooks).

#### Secrets of tools

`goworker secrets set NAME` asks for a value and keeps it in the state directory, and `goworker secrets list` names the ones that have a value. The configuration only has the reference. Set it before you publish or right after. A publication deletes the secrets that no tool names. See [Security](SECURITY.md#secrets-of-tools).

In the window, **Tools** → **+ New tool** does all of this, and lists the tools of a server so that you choose which ones to expose.

#### Tools made of code

A tool of kind `code` is a function that you write in Go or Python. Something goes in, something comes out:

```go
package tool

import "math"

type Input struct {
	Net     float64 `json:"net"`      // Amount before tax
	TaxRate float64 `json:"tax_rate"` // Percent, like 21
}

type Output struct {
	Total float64 `json:"total"` // Amount to pay
}

// Run does the work. Return an error to say what went wrong.
func Run(in Input) (Output, error) {
	return Output{Total: math.Round(in.Net*(100+in.TaxRate)) / 100}, nil
}
```

In Python, `Input` and `Output` are dataclasses, and the function is `def run(data: Input) -> Output:`. GoWorkerAI reads the rest from the code: a field is a text, a number, or yes or no, with its comment as the description that the agent reads. A field with `omitempty`, or with a default in Python, is optional. The code can use the standard library of its language and nothing else.

Write it in the tab **Tools**, which checks it as you go, or in a file:

| Command | What it does |
| --- | --- |
| `goworker tools list` | The tools, their state, and the languages of this computer. |
| `goworker tools save NAME FILE` | Keep a draft. The file is JSON with `description`, `language`, `source`, `outside` and `examples`; `goworker tools show NAME` prints one. |
| `goworker tools check NAME` | Compile it and run its examples. |
| `goworker tools try NAME FILE` | Run it once for real, with the inputs of the file. |
| `goworker tools on NAME` | Check it and publish it. |
| `goworker tools discard NAME` | Delete the draft, or the changes that are not on. |
| `goworker tools install go` | Download Go for GoWorkerAI alone, when the computer has none. |

**A tool needs at least one example before it is on**, and all of them must pass. An example says what goes in, and what must come out, or that it must fail:

```yaml
tools:
  - name: add_tax
    kind: code
    language: go
    source: |
      package tool
      …
    description: Adds the tax to an amount.
    examples:
      - input: {net: 100, tax_rate: 21}
        output: {total: {is: exactly, value: 121}}
```

`is` is `exactly`, `contains` for a text, or `any`. With `fails: true` the example must fail, with an error that contains `error`.

**`outside: true`** says that the tool sends, publishes, pays or deletes something. It must be there, `true` or `false`, when the code can reach the network or run programs. The examples of such a tool never do it for real: GoWorkerAI answers each request with the `answer` of the example, `{status, body}`, and shows what would have been sent. A step of a task uses it at most 10 times. An error that `Run` returns says that it did nothing, so a person can try again. The exceptions are a connection that broke or took too long after it was made, and code that ends without a result or with one that JSON cannot hold, such as a `NaN`: then it [may have acted](#actions). So return the error of the request itself: in Go, wrap it with `%w`; in Python, let it go up or raise yours inside the `except`. In Go, prefer `http.DefaultClient`, which uses `http.DefaultTransport`: with a transport of your own, every failed request counts as one that may have acted, also a refused one. A redirect that leads nowhere may have acted too, because the first address already got the request.

**Keys.** The code asks for a key as an environment variable, `os.Getenv("WHATSAPP_TOKEN")`, and GoWorkerAI keeps its value as the [secret](#secrets-of-tools) `whatsapp_token`. It is not in the code or in the configuration.

Go 1.22 or later, or Python 3.8 or later, must be on the computer of the daemon. A draft lives in the state directory; a tool that is on is part of the configuration, so the tasks that already run keep the version that they started with. Taking a tool out of the configuration keeps its code as a draft, with its keys; `discard` deletes both. See [Security](SECURITY.md#tools-made-of-code) for what the code can reach.

Grants name a definition, an exposed MCP tool, or all exposed tools with `.*`. Unknown grants are rejected.

### Launching tasks from an agent

A coordinator profile can queue tasks of its own when the `task.submit` hub tool lists the workflows it may launch:

```yaml
tools:
  - name: task.submit
    kind: hub
    workflows: [implement-review, review-diff]
    max_children: 3
  - {name: task.status, kind: hub}
  - {name: task.note, kind: hub}
profiles:
  coordinator:
    adapter: claude
    access: read_only
    tools: [task.submit, task.status, task.note]
```

The profile calls `goworker agent task submit --workflow W --inputs <json> [--project P] [--base TASK] [--acceptance TEXT]` or `goworker agent call task.submit --json '{"workflow": W, "inputs": {...}}'`. The tool's input schema is built in: `workflow` must be one of the listed workflows, `inputs` is an object checked against that workflow's inputs, and `base_task` and `acceptance` are optional. The child runs in the parent's project, unless `project` names [another one](#one-team-for-several-projects), with `source: agent` and `parent_id` set to the launching task. Both paths follow the same rule: a profile without the grant, or a workflow that is not listed, fails with `TOOL_DENIED`.

- `workflows` is only valid on `task.submit`. It lists 1 to 16 unique, existing workflows.
- Every listed workflow must end with an approval step, so each launched task stops for a person before it is delivered.
- A listed workflow may only reference profiles and role members without the `task.submit` grant, so launched tasks cannot launch tasks themselves.
- `input_schema` cannot be combined with `workflows`.
- `projects` lists the other projects where an agent with the grant may launch. It requires `workflows`, and at least one of them must run on each project. Leave it out to keep every child in the project of the task that launches it.
- To build on the work of an earlier task of the mission, the coordinator passes `base_task` once that task has succeeded. See [Building on another task](#building-on-another-task).
- `max_children` limits how many tasks one parent may launch, from 1 to 20. It defaults to 3 and requires `workflows`.
- An identical submission from the same parent (same workflow and inputs) returns the existing child with `deduplicated: true`, before the limit is counted, so a retried call never queues a duplicate.
- `workflows`, `projects` and `max_children` are part of the tool definition, so changing them changes workflow authority. Definitions without them hash as before.

Agents can launch and follow tasks and add notes. Approving, rejecting, cancelling, applying configuration, and resuming the hub stay with a person: agent tokens are refused on those operator routes, and those routes also require the operator token, which agents are not given. A process of the same user that can read the state directory can still read that token, so with `isolation: none` keep coordinator profiles at `access: read_only` so they cannot run commands that read it. See [Security](SECURITY.md).

### One team for several projects

A team is not tied to a repository. List every project in the `projects` of a workflow and its members work in all of them, each task in one:

```yaml
projects:
  api: {root: /work/api, check: {argv: [go, test, ./...]}}
  web: {root: /work/web}
tools:
  - {name: task.submit, kind: hub, workflows: [implement], projects: [api, web]}
workflows:
  goal: {projects: [api, web], steps: [...]}
  implement: {projects: [api, web], steps: [...]}
```

- With `projects` in `task.submit`, a coordinator can split a goal between projects. It names one with `project` when it launches a task. Its prompt lists the ones that it can use.
- An agent only has the files of the project of its task, also a coordinator. It tells each task what the others provide or expect.
- `base_task` stays inside one project, and each task is delivered in its own.
- A project without `check.argv` leaves out the check steps of its workflows. Its tasks record `step_skipped` and never `check_passed`, so [by risk](#risk-based-approval) a person decides. `goworker config validate` warns about it. Once projects are connected, a workflow with a check step needs a check command in at least one of its projects.

### Skills

A skill is a guide in Markdown that an agent reads when it helps with its work, with other files if it needs them. In the window, open a member in **Team**: under **Skills** you write one, or open a `.md` file or a folder, and choose which ones the member has. The same skill can serve several members.

In a manifest, skills are folders relative to its directory. Each folder needs a
`SKILL.md` with YAML front matter containing a `name` matching the manifest
key and a nonempty `description` of at most 1024 characters. Names use
lowercase letters, digits and hyphens, begin with a letter or digit, and have
at most 64 characters. A skill can contain at most 64 regular files totaling
256 KiB; symlinks and `..` path components are not allowed.

```yaml
skills:
  review: {path: skills/review}
profiles:
  reviewer:
    adapter: claude
    skills: [review]
```

For example, `skills/review/SKILL.md` can contain:

```markdown
---
name: review
description: Review the proposed change
---
Check the change for correctness and report findings.
```

The CLI copies the files into the revision when applying the manifest. The
stored form of an entry has `description` and `files` (each with a `path` and
base64 `data`) in place of `path`, and an entry cannot have both. Later edits
take effect only after the next apply and change workflow authority for
profiles that use the skill. Claude Code receives a temporary plugin outside
the workspace; Codex receives temporary files under `.agents/skills` in the
workspace. These files are removed after the step and omitted from Git evidence,
and workspaces ignore that directory. An existing skill in the workspace
with the same name causes the step to fail rather than being overwritten. Skills are not delivered to
antigravity, command, or fake providers.

### Direct MCP servers

A profile grant for a `direct` MCP server configures the server in Codex or Claude Code. A grant for the server, `server.*`, or an individual `server.tool` grants the entire server; the agent CLI cannot enforce per-tool filtering. Direct calls bypass the broker and are not checked or audited by GoWorkerAI, although the agent event stream may report them. Direct MCP servers are excluded from the broker discovery catalog (`goworker agent help`, `tools`, `describe`, and `goworker agent mcp`). Use direct mode only for trusted servers. Config validation and apply print these warnings to stderr and include them in the JSON response without failing validation.

Claude Code receives a temporary mode-0600 configuration in the attempt artifacts directory, removed after the run. Server environment references are resolved when the step starts. Codex direct servers cannot declare `env`: validation rejects such grants because safe environment forwarding is unavailable. Codex may also load servers from its own configuration.

### `projects`

| Field | Required | Meaning |
| --- | --- | --- |
| `root` | yes | Absolute path to the repository. It cannot be `/`. |
| `base_branch` | no | Local branch (at most 200 characters, valid as a Git branch name) that task workspaces start from. By default they start from the branch checked out in `root` at that moment. Either way the task records the branch, and `goworker deliver` uses it by default. Part of project and workflow authority; omitting it leaves the project's authority unchanged. A change does not hold tasks that already run. |
| `max_parallel` | no | Project reservation limit, from 1 to 64. Defaults to 1. |
| `setup.argv` | no | Fixed command that prepares the copy of the project where a task works, such as `[npm, ci]`. See [Dependencies](#dependencies). Same form as `check.argv`. Part of project and workflow authority. |
| `setup.timeout` | no | Timeout for the setup, from `1s` to `24h`. Defaults to `10m`. Needs `setup.argv`. |
| `check.argv` | for check steps | Fixed command as an argv array of at most 256 nonempty entries of at most 4 KiB each. The program must be an absolute path or a name on `PATH`. Run a script of the project with its interpreter, such as `["sh", "check.sh"]`. |
| `check.format` | no | Set to `go_test` to collect Go test text diagnostics from a wrapper. Needs `check.argv`. Part of project and workflow authority. Supported direct `go test` commands are detected from argv. |
| `check.timeout` | no | Timeout for the check process group, from `1s` to `24h`. Defaults to `10m` when a check command is configured. Needs `check.argv`. |
| `check.max_parallel` | no | How many tasks of the project may run this check at once, from `1` to the project's `max_parallel`. Defaults to `1`. A check that finds every slot taken waits: the task stays `running` at the check, records `check_queued`, and neither fails nor uses a fix attempt. Cancelling the task ends the wait. The slot is held through `check.lint` and freed when the check passes or fails. Needs `check.argv`. Part of project and workflow authority; omitting it leaves the project's authority unchanged. |
| `check.lint` | no | Optional second command, `{argv, timeout}`, run in the same check step after `check.argv` passes. Needs `check.argv`, takes no `format`, and `timeout` defaults to `10m`. A nonzero exit fails the check with the lint output and its own log, and the failure is always in scope: it is never classified as out of scope, and retries follow `max_fix_attempts`. Part of project and workflow authority. |
| `rails` | no | Rails for workflows on this project. See [Rails](#rails). |

### `profiles`

| Field | Required | Meaning |
| --- | --- | --- |
| `adapter` | yes | `fake`, `codex`, `claude`, or `antigravity`. |
| `model` | no | One explicit model for the adapter, on one line of at most 256 bytes. Omit both model fields to use the adapter's default. |
| `models` | no | One to four distinct model names for the same adapter, in preference order, each valid as `model`. Mutually exclusive with `model`. |
| `model_strategy` | no | `fallback` (default) or `rotate`. Requires at least two entries in `models`. |
| `effort` | no | Reasoning effort of the model: `low`, `medium`, `high`, `xhigh`, or `max`. Omit it to use the agent's own. Not part of the workflow authority. See [Reasoning effort](#reasoning-effort). |
| `alternates` | no | One to three other providers that share the work of the profile, in order, each `{adapter, model}`; `model` is optional. Every adapter must support the access, network, and limits of the profile. Mutually exclusive with `models`. |
| `adapter_strategy` | no | `fallback` (default) or `rotate`. Requires `alternates`. See [Several providers](#several-providers). |
| `skills` | no | Names of top-level skills granted to this profile. |
| `instructions` | no | Inline text of at most 64 KiB. Mutually exclusive with `instructions_file`. |
| `instructions_file` | no | Path relative to and contained in the manifest directory. Read by the local CLI and stored as inline instructions on apply. |
| `isolation` | no | `none`, the default and the only value, for manual, trusted runs. |
| `timeout` | no | Time allowed for each agent invocation, from `1s` to `24h`. Defaults to `30m`. After a timeout, an editing step can continue up to twice in the same workspace. A read-only step can retry once. |
| `max_turns` | no | Maximum turns for one agent step (`1` to `500`). Part of the workflow authority hash. Supported only on `claude` (passes `--max-turns N` and fails the step with `turn limit reached (N)` when exceeded); rejected on `codex`, `antigravity`, and `fake` with `UNSUPPORTED` at `profiles.ID.max_turns`. |
| `max_continues` | no | Additional invocations allowed for an unfinished agent step, from `0` to `4`. Default: `0`. Supported by `fake`, `codex`, `claude`, and `antigravity`. A positive value is part of the workflow authority hash. See [Step continuation](#step-continuation). |
| `max_output_bytes` | no | Agent output one step may produce, from `1024` to `16777216` bytes. Default: 4 MiB. Part of the workflow authority hash. Enforced by the hub for every adapter: past the limit the step fails with `output limit reached (N bytes)` and its process group is stopped; nothing is truncated silently. |
| `access` | no | What the agent may do in the workspace: `read_only` (default; read files, no writes, no commands), `edit` (read and write files, no commands), or `edit_and_run` (also run commands, confined to the workspace as far as the CLI can enforce). See [Access and network](#access-and-network). |
| `network` | no | `false` (default) gives the agent's own tools and commands no network. `true` allows it. |
| `native.mcp` | no | Reserved list of MCP servers. Omit it or leave it empty. |

`native.shell` no longer exists. A manifest that sets it fails validation with `UNSUPPORTED` at `profiles.ID.native.shell` and a message that names `access`.

### Model selection and usage limits

Use `goworker models [PROVIDER] [--refresh] [--json]` to see model IDs and names
from the provider CLIs installed on the daemon host. The supported provider
names are `codex`, `claude` and `antigravity`. With no provider specified,
the command lists all three. Discovery uses `codex debug models`, `agy models`
and a Claude Code stream-JSON initialization request. Each catalog command has
a 15-second timeout and a 2 MiB output limit. Discovery sends no inference
prompt. The daemon refreshes a successful reading on the next request after
five minutes, retries failures after 30 seconds, and reads again immediately
with `--refresh`.
The catalog is advisory. You can still save an explicit model ID when it is
missing or the provider cannot list its models.

With `fallback`, a new step starts with the first available model in the list. With
`rotate`, it starts with the available model whose recorded input plus output
tokens are lowest over the last 24 hours for that adapter and model. List order
breaks ties. This balances usage across the models' quotas using recorded tokens.

The choice belongs to the task step and carries through check repairs,
continuations, review revisions, and quota resumes. On a usage-limit refusal,
the hub marks that model exhausted until the reported reset, or for 15 minutes
if the deadline is unknown. A provider-scoped refusal exhausts every model on
that adapter. The hub chooses an available replacement using the profile's
strategy and starts a new session in the same workspace with the original step
prompt and a short instruction to continue from the partial changes. If every
model is exhausted, the task waits until the earliest reset or until a usage
reading after the refusal shows room in every applicable window of an eligible
provider. While tasks wait, the hub reads each such provider at most once every
ten minutes for automatic recovery. The readings use no tokens. If the same
step pauses for quota again after an early resume, it waits for its scheduled
renewal. Model choices and this retry rule survive a daemon restart.

All models in `models` share the same adapter and permissions. Model lists
and strategies are excluded from workflow authority. The fake adapter supports
`quota-<duration>` model names such as `quota-30m` to simulate a model-scoped
refusal for dry runs.

### Reasoning effort

`effort` says how hard the model thinks before it answers. More effort takes
longer and uses more tokens. It applies to every model and provider of the
profile. Each adapter passes it to its CLI:

| Adapter | Argument |
| --- | --- |
| `codex` | `-c model_reasoning_effort="EFFORT"` |
| `claude` | `--effort EFFORT` |
| `antigravity` | `--effort EFFORT` |
| `fake` | none; it has no model |

Without `effort`, the CLI decides. Codex uses the default of each model, which
is `low` for some of them, so set it when the work needs more thought.

Publication rejects any other value. It does not check that the model accepts
the effort, because the catalog of a provider can be out of reach. The member
editor of the window offers only the efforts that the catalog lists for the
model, and `GET /models` returns them. Codex and Claude Code list them;
Antigravity does not.

`goworker doctor` prints the effort of each profile, or `agent default`, also
when its CLI is missing or does not answer. With `--json`, the row of such a
profile has no `version` and says why in `error`.
`goworker report` prints the one each step asked for. Changing it does not change
the authority of the profile, so it needs no confirmation.

### Several providers

`alternates` lets one member use more than one subscription:

```yaml
profiles:
  implementer:
    adapter: codex
    alternates:
      - {adapter: claude, model: sonnet}
    adapter_strategy: rotate
    access: edit_and_run
team:
  implementer: {profile: implementer, role: Implementer, max_parallel: 2}
```

With `fallback`, every task uses `adapter` until its quota runs out and then the
next alternate, even in the middle of a step. With `rotate`, each new task goes
to the provider that has waited the longest, so a second task starts on the
second provider. Give the member a `max_parallel` of at least the number of
providers, and `max_slots` and the project room for them, to have them work at
the same time.

A step stays on its provider through check repairs, continuations, and change
requests, so the conversation goes on. When that provider runs out of quota,
another one takes over in the same workspace, as with models, and starts a new
conversation. The task waits only when every provider is exhausted.

A `cross_provider` step never runs on the provider that made the edits. The
alternates and their executables are part of the workflow authority; the
strategy and the models are not.

### Provider login problems

When an agent step fails because the provider CLI is not logged in, or its session
expired or was revoked (Claude Code, Codex, and Antigravity messages are
recognized), the task does not fail. It pauses with the reason `login_required`
and no resume time, keeps its workspace, and records a `paused` event. Log
in again with the provider's command (`claude auth login`, `codex login`, or
`agy login`), then run `goworker resume` to queue the paused tasks again.
With `alternates`, the next provider goes on instead, and the task pauses for
this reason only when every provider of the profile is signed out.

When an agent step fails with an error the adapter does not recognize, the hub
runs that provider's connection check once, the same check
the provider list uses. If it reports the provider signed out, the failure is
handled as a login problem. Otherwise the step fails as before. The check
reports login state only, so an unrecognized failure is not treated as a usage
limit.

### Access and network

One setting means the same thing for every adapter. Each adapter maps it to its own CLI controls, and validation rejects a pair the adapter cannot enforce, naming the adapter at `profiles.ID.access` or `profiles.ID.network`. No setting selects a broad bypass mode (Claude Code `bypassPermissions`, Codex `danger-full-access`).

| `access`, `network` | `fake` | `codex` | `claude` |
| --- | --- | --- | --- |
| `read_only`, `false` | yes | `--sandbox read-only` | `Read`, `Grep`, `Glob` |
| `read_only`, `true` | yes | rejected: its read-only sandbox has no network switch | adds `WebFetch`, `WebSearch` |
| `edit`, `false` | yes | rejected: Codex cannot write files without also running commands | adds `Edit`, `Write` |
| `edit`, `true` | yes | rejected | adds `Edit`, `Write`, `WebFetch`, `WebSearch` |
| `edit_and_run`, `false` | yes | `--sandbox workspace-write` | adds `Bash` inside Claude Code's command sandbox: writes only in the workspace, no network |
| `edit_and_run`, `true` | yes | `--sandbox workspace-write -c sandbox_workspace_write.network_access=true` | same sandbox with network allowed, plus `WebFetch`, `WebSearch` |

Antigravity requires `agy` on macOS or Linux. Its mapping is:

| Access | Network false | Network true |
| --- | --- | --- |
| `read_only` | Read only; URL fetches and commands denied | Read only; web allowed, commands denied |
| `edit` | Workspace writes; URL fetches and commands denied | Workspace writes and web; commands denied |
| `edit_and_run` | Rejected: command children could reach the network | Workspace writes, commands and web allowed |

The macOS sandbox restricts writes to the workspace (except in `read_only`), a per-attempt temporary directory, and shared `~/.gemini/antigravity-cli` state. It permits reading the user's keychain files and `~/.gemini` for sign-in, and `~/.local` for the executable. Other paths outside the home directory remain readable. MCP tools and workflows are denied in CLI settings, so the user's own MCP servers are unreachable. Profiles for this adapter must set `network: true`: its web search tool runs through the model API and no CLI setting removes it, so `network: false` cannot be enforced and is rejected. On macOS the per-attempt directory is created beside the log, under home and outside the workspace. A workspace under the system temporary directory is rejected on both platforms.

On Linux, install Bubblewrap at `/usr/bin/bwrap` and sign in with `agy` as the daemon user. The sandbox shows the workspace, read-only system runtime directories, a private `/tmp`, and `~/.gemini` for sign-in and session data. Only `~/.gemini/antigravity-cli` is writable in the home directory, apart from the workspace when its access allows edits. Both Gemini paths must be real directories when present. The daemon's other state and the host `/proc` are absent. Where the system allows it, the sandbox mounts a new `/proc` that shows only its own processes. Where mounting it is refused, as in most containers, `/proc` holds only a link at `/proc/self/exe` to `agy`, which reads it before each command. With that link, basic commands such as `ls` and `cat` do not work on images where they are one program that checks `/proc/self/exe`, as in recent Ubuntu: use a Debian image there. The dedicated project Go build cache, when supplied, is writable at `/tmp/go-build`. Command permissions and the network requirement are the same on macOS and Linux. Before launching a task step, the adapter checks that Bubblewrap enforces the mounts, and this check chooses between the two forms of `/proc`. If the probe fails, check Bubblewrap and user namespace support from the daemon's own environment.

`goworker doctor` prints each profile's `access` and `network`, and with `--json` the `flags` that enforce them.

### Team

The optional `team` section maps member names to profiles and roles. The revision snapshot stores the roster for `goworker team` and `GET /team`. For each role step, workflow authority includes the role, its `cross_provider` flag, and each matching member's name, profile reference, and profile authority in member name order. Member descriptions and `max_parallel` are excluded from the authority hash, as are members of roles the workflow does not use.

- Member names must match `^[a-z][a-z0-9-]{0,31}$`.
- `profile` must reference a profile defined in `profiles`. Two members may share the same profile.
- `role` must be 1 to 64 characters on a single line.
- `description` must be 1 to 200 characters on a single line.
- `max_parallel` accepts integers from 1 through 8 and defaults to 1. It is how many role steps the member runs at once. See [Role steps and member queues](#role-steps-and-member-queues).
- A team can work without a member that launches tasks. Goals then go straight to a workflow, and `goworker config validate` and `goworker config apply` warn about it. To change it, grant the `task.submit` hub tool, with a `workflows` list, to the profile of a member. See [Launching tasks from an agent](#launching-tasks-from-an-agent).

```yaml
team:
  pilot:
    profile: coordinator
    role: Coordinator
    description: Queues child workflows.
  ada:
    profile: senior-dev
    role: Engineer
    description: Implements backend changes and fixes.
  grace:
    profile: reviewer
    role: Reviewer
    description: Reviews diffs and test evidence.
    max_parallel: 2
```

Limits to know: Codex and the Claude Code command sandbox confine writes and network, and a command may read files outside the workspace. The daemon only makes the Claude Code sandbox refuse its own [private files](SECURITY.md#residual-risk). Codex reads your `~/.codex/config.toml`, even though the daemon clears the environment, and MCP servers configured there join the run; this release cannot remove them (`-c mcp_servers={}` drops only some, and `--ignore-user-config` leaves account-level connectors), so keep sensitive MCP servers out of the Codex configuration that GoWorkerAI uses.

### `workflows`

Each workflow has:

- `description`: optional text of at most 500 characters that says what the workflow is for. People see it in **New task**, and other agents read it with `goworker workflows` or the `workflows_list` tool to choose one.
- `projects`: required list of unique project IDs the workflow may run against.
- `inputs`: optional map of input names to definitions (see below).
- `steps`: required ordered list.
- `starts_from`: optional name of the input that says which branch or pull request a task starts from. See [Starting from a branch or a pull request](#starting-from-a-branch-or-a-pull-request).
- `fresh_session`: optional boolean, default `false`. `true` turns off provider session continuation for every agent step. See [Secrets](#secrets).
- `rails`: optional rails for this workflow. See [Rails](#rails).

Step types:

| Type | Fields | Behavior |
| --- | --- | --- |
| `agent` | `id`, exactly one of `profile` or `role`, optional `prompt` (at most 16 KiB), `from`, `context`, `output`, `check`, `cross_provider`, `max_fix_attempts`, `wake`, `rework`, `fresh_session`, `asks`, and `allow_empty` | Runs the profile's adapter, or the profile of a team member with the role, in the task workspace. The prompt includes the named earlier steps' evidence. When `from` is omitted, it includes the most recent available evidence and, when that is a check, also the evidence of the agent step it verified. |
| `check` | `id` | Runs the `check.argv` of the project chosen at submit, in the task workspace. |
| `tool` | `id`, `tool`, optional `with` and `on_failure` | Uses one tool of the team once, without an agent. See [Tool steps](#tool-steps). |
| `action` | `id`, `action`, optional `with`, `approval`, `ask_when` and `on_failure` | Merges the work, opens a pull request or uses a tool, after a person approves exactly that. See [Actions](#actions). |
| `workflow` | `id`, `workflow`, optional `project`, `for_each`, `with`, `wait`, and `on_failure` | Starts tasks in another workflow and can wait for their results. See [Sending work to another workflow](#sending-work-to-another-workflow). |
| `approval` | `id`, `of`, optional `max_revisions`, `revise`, `policy`, `judge` | Creates a checkpoint approval for earlier agent or check steps with recorded evidence. The last named step's snapshot must still match the workspace. The [risk gate](#risk-based-approval) decides whether it waits for a person. |
| `parallel` | `id`, `branches`, and optional `on_failure` | Runs two to eight branches of steps at the same time and combines their changes. See [Parallel branches](#parallel-branches). |
| `decision` | `id`, `paths`, optional `else` and `unknown` | Chooses one of several paths with rules, without an agent. See [Decisions](#decisions). |

`check: true` inserts a check step immediately after the agent step when the manifest is loaded. The inserted ID is the agent ID followed by `.check` and must be valid and unique in the workflow. Each approval's `of` list automatically includes the inserted check immediately after any reference to the agent step. The agent profile or every member of the agent role must have `edit` or `edit_and_run` access, every workflow project must configure `check.argv`, and the next declared step cannot be an explicit check. The default is `false`.

`max_fix_attempts` accepts an integer from 1 through 5 on an agent step with `check: true` or an immediately following explicit check. Omit it to disable retries. When the check exits with a nonzero status, each retry starts a new turn with the original prompt and a bounded excerpt of the latest check output (its end and, when it is long, up to 8 KiB of the lines before that report a failure), then runs the same check again. Each run uses the check timeout. If the check still fails when the retries are exhausted, the task fails with `check_failed` and the last check output: the last 4 KiB or, when the output is longer and has lines that report a failure, up to 2 KiB of those lines under `Lines that report a failure:` followed by the end under `End of the output:`. The same holds for a failed `check.lint`. An approval that references either step of a retried pair includes both steps' full attempt history in execution order.

`role` matches the role of one or more team members exactly. On a role step, `cross_provider: true` requires an earlier edit-capable agent step. For each member of that step's role, or its fixed profile, the reviewer role must have at least one member on a different adapter. Validation uses the nearest earlier agent step with an edit-capable profile or member.

### Role steps and member queues

A role step runs on one team member of its role, with that member's profile: its adapter, model, access, tools, skills, and limits. The hub picks the member when the task reaches the step:

1. The member that already ran this step in the same task. A revision therefore goes back to the same implementer and can resume its provider session under the [approval revision rules](#approval-steps-and-revisions). If it has no quota left, another member can [take the step over](#when-a-member-runs-out-of-quota).
2. Otherwise, any member of the role that passes the cross-provider rule and has a free place: the one running the fewest role steps, then the first by name.

With `cross_provider: true`, members on the adapter that ran the task's nearest earlier edit-capable agent step are not eligible. A role step whose role has several adapters can therefore pair, for example, a Codex implementer with a Claude reviewer and the reverse.

Each member runs at most `max_parallel` role steps at once. When every eligible member is busy, the task waits in an in-memory queue. Waiting tasks are served in submission order. A waiting task stays `running` at the step, keeps its dispatch slot and project reservation, and records `member_queued`. The step timeout starts only when the agent runs.

The member's place lasts through the agent run, the check that immediately follows the step (including `check: true`), and its repairs. The place is freed when the task moves on, pauses for an approval or a usage limit, or ends. Cancelling a waiting task removes it from the queue. Tasks that resume after a daemon restart join the queues again in submission order. Members are identified by name across revisions. When several members are eligible for a role step, the hub skips the members whose provider (and model, when the profile names one) has an active quota pause, as long as at least one eligible member still has quota; if every eligible member is exhausted, the step waits as before. A member is eligible again once its quota resumes.

#### When a member runs out of quota

A step goes to another member of the same role when the one that has it is out of quota: the changes that a review asked for, a step that the limit cut halfway, or the repair of a failed check. The new member works in the same workspace, gets the same instructions and review comments, and starts a new conversation.

The other member needs both of these:

- Quota, a provider that is not signed out, and a free place right now. A busy member is not waited for.
- No role on the other side of a review in this task. Who reviewed the work never gets the changes, and who did the work never gets the review. A step counts as a review when it has `rework` or `cross_provider`, when an approval names it as `judge`, or when its profile cannot edit. If a parallel branch has a review step of the same role, nobody takes the changes over.

Its permissions are its own, which can be wider, as when a step is first given to any member of the role: put in one role only members that may do the same work.

If nobody can, the task pauses until the limit ends, as with a single member. While it waits, the hub looks every second for someone who can go on, which can also be a member that had the step before and has quota again. An early renewal is only looked for at the provider of the member that had the step last.

The step moves only when its member has no quota, so it does not go back by itself: the new member keeps it for its repairs and later rounds. Review rounds, `max_continues`, automatic retries and budgets count for the task and do not start again. All of this survives a daemon restart. A step with `wake` never moves, because only its own coordinator knows what it launched.

#### Dispatch limits

Size dispatch limits for the queues. A waiting task holds a slot, so `max_slots` and each project's `max_parallel` should be at least the sum of `max_parallel` of the members whose roles the workflows use. Otherwise members can stay idle while waiting tasks fill the slots. `goworker config validate` and `config apply` print a warning in that case. To review more work in parallel, add `role: reviewer` members or raise their `max_parallel`.

```yaml
workflows:
  implement:
    projects: [app]
    steps:
      - {id: implement, type: agent, role: implementer, check: true, max_fix_attempts: 2}
      - {id: review, type: agent, role: reviewer, cross_provider: true}
      - {id: gate, type: approval, of: [implement, review], revise: implement}
```

### Dependencies

Each task works in a new copy of the project with the files that Git holds. What Git ignores, such as `node_modules` or `.venv`, is not there, and tests that need it fail. `setup` installs it:

```yaml
projects:
  shop:
    root: /path/to/shop
    setup: {argv: [npm, ci], timeout: 10m}
    check: {argv: [npm, test], timeout: 10m}
```

- It runs once in each copy, before the first step that has a check or whose agent may run commands, and again before the check of a delivery. A flow that only reads does not run it.
- It runs outside the sandbox of the agents, as your user and with your network, like the check.
- If it fails, the task fails before any agent starts, and `setup_failed` comes with the end of its output. The whole log is the one of kind `setup` in `goworker logs TASK`.
- Use a command that leaves the files that Git holds as they are, such as `npm ci` and not `npm install`. A change that it makes counts as work of the task.
- An agent without network cannot install a package that it adds. Add it yourself first.

`goworker init` and the window propose the command from the lock file: npm, pnpm, Yarn, Bun or uv. In the window you choose the language, which is detected, and you can change its commands, then or later in **Settings**, **Commands of the project**. For a `package.json` with dependencies and no lock file they propose `npm install --no-package-lock`.

### Questions of an agent

`asks: true` on an agent step lets its agent ask for something that the task does not say, in place of guessing:

```yaml
workflows:
  reply:
    description: Answers a customer from the history of their order.
    projects: [shop]
    inputs:
      mail: { type: string, required: true, max_bytes: 8000, description: The whole mail of the customer. }
    steps:
      - { id: write, type: agent, role: support, asks: true }
```

- The agent ends its reply with `{"status":"needs_answer","question":"..."}` and nothing else in that object. The daemon tells it how, and when it is right to ask.
- The task pauses with the reason `answer_needed`. It frees its slot and its place in the project, and keeps its workspace.
- Whoever asked for the task answers: a person in the window or with `goworker answer TASK "..."`, or another agent with the `task_answer` tool. The same step then goes on, in the same conversation when the provider keeps one, and the later steps get the answer too.
- A task can ask 5 questions. One more fails the task. A repair after a failed check cannot ask.
- An answer is data. It never approves an action nor changes what the agent may do. Do not answer with a secret: use the [secrets of tools](#secrets-of-tools).
- A step with `wake` cannot have `asks`. Let an earlier step ask.

### Agent step context

```yaml
context:
  touches: [internal/workflows/, README.md]
  evidence: references
```

The prompt presents the reading list as JSON before the agent explores the workspace. It asks the agent to start with those paths, read relevant project instructions, and expand its search for concrete dependencies. The context is prompt guidance and leaves access, approvals, and workflow authority unchanged.

Use either `touches` for a literal list or `touches_input` to name a declared string input. That input contains one path per LF-separated line with an optional final LF. An omitted optional input supplies no reading list. The manifest validates literal lists at configuration load, and the daemon validates input lists before admitting a task.

A list may contain up to 32 distinct, workspace-relative slash paths, each at most 256 UTF-8 bytes. A path names a file or a directory. Without a trailing `/`, a directory path covers the files directly in it; with a trailing `/` it also covers its subdirectories, so `internal/platform/process/` covers that directory and everything under it. Globs such as `internal/x/*_test.go` are not accepted; name the directory instead. Absolute and drive-prefixed paths, empty or dot segments, backslashes, glob characters (`* ? [ ] { }`), and control characters are invalid.

`evidence: full` is the default. `evidence: references` keeps the selected evidence entries' step, snapshot, report and log references and any typed handoff in the prompt. It omits their inline prose reports. Task inputs, reviewer feedback, and stored evidence are preserved.

A step whose profile has `access: read_only` also gets the files the workspace has changed since the task began, so a reviewer sees new files that `git diff` leaves out. When the latest evidence entry the prompt includes has a workspace change, the JSON data gains a `changes` object: `files` lists each changed path with a `status` (`added`, `modified`, `deleted`, or `renamed`, which also gives the old path as `from`) and its `added` and `removed` line counts, and `omitted` counts the files left out when the list passes 200 paths or 16 KiB of JSON. The hub builds it from the step's stored diff artifact. Paths are data like the inputs. Steps with `edit` or `edit_and_run` access, and steps without a change, get the same prompt as before.

When the preceding agent step declares paths through `touches` or `touches_input`, the hub compares failed Go packages and their local test dependencies with those paths and with workspace changes since the task began. A trailing slash covers descendants. If every failure is outside both sets, the task ends with `check_failed_out_of_scope` before a repair starts. Scope classification does not change access, approvals, or workflow authority. An eligible repair receives the resolved paths, parsed tests, and check excerpt.

Scope classification requires a direct `go test` command with simple package selectors and optional `-json`, `-race`, `-trimpath`, or `-count=1`. The hub uses `go list -deps -test` with the same selectors and race setting. Ignored workspace files, `go.mod` and other module files, and files inside a failing package's directory tree (possible test or embedded data) can make the scope inconclusive. Touches and changes that name only non-Go paths outside every failing package, such as `desktop/frontend/` or a workflow file under `.github/`, leave every failing Go package out of scope. Leave the scope undeclared when the check can affect packages outside the Go import graph.

Go skips packages whose code and test inputs did not change, so a check without `-count=1` repeats only the packages a repair touched or that failed. Add `-trimpath` to share those results between task workspaces, whose paths differ: `argv: [go, test, -race, -trimpath, ./...]`. In a new workspace, packages whose tests read repository files still run once, because Go compares modification times. Go tracks only what the test process itself reads inside its module. Keep `-count=1` for a project whose tests depend on something else, such as a network service, a database, another module, or files read only by a program they start.

With `check.format: go_test`, a wrapper can supply parsed test diagnostics for a repair. Wrapper build flags, working directories, and other checks cannot be determined from Go test output, so the wrapper retains the configured retry policy with `scope_result: unknown`. Use this format for wrappers whose failing exit status represents Go test failures. A wrapper that continues after a Go test failure to run linters or other checks may produce diagnostics that describe only the Go tests. The result also stays `unknown` when `max_fix_attempts` is omitted or the retry budget is exhausted.

### Decisions

A `decision` step takes one of several paths by rules, without an agent and without tokens. The steps of a path are inside it. The paths join again below the decision.

```yaml
steps:
  - id: classify
    type: agent
    profile: reader
    output:
      fields:
        - {name: kind, type: string, required: true, max_bytes: 20, enum: [invoice, claim, other]}
        - {name: amount, type: decimal}
  - id: route
    type: decision
    unknown: wait
    paths:
      - name: big-invoice
        label: Big invoice
        match: all
        rules:
          - {field: classify.kind, is: equals, value: invoice}
          - {field: classify.amount, is: greater_than, value: "1000"}
        steps:
          - {id: review-invoice, type: agent, profile: accountant}
      - name: other
        rules: [{field: classify.kind, is: equals, value: other}]
        then: finish
    else:
      steps:
        - {id: answer, type: agent, profile: writer}
  - {id: ok, type: approval, of: [classify]}
```

- `paths` has 1 to 10 paths, read in order. The task takes the first one whose rules are met. `else` is the last path, for every other case. It always exists, also when you leave it out: then it has no steps.
- A path has a `name`, unique in the decision, with the format of an ID; `else` and `wait` are reserved. `label` is optional text for people, at most 80 characters. `rules` has 1 to 10 rules, and `match` is `all` (default) or `any`. `steps` can be empty.
- `then` is `continue` (default) or `finish`, which ends the task after the steps of the path.
- A path can hold another decision, but no more levels than that. The limit of 64 steps counts those inside the paths.

**Rules.** `field` names what to look at:

| Field | Reads |
| --- | --- |
| `input.NAME` | An input of the task. |
| `STEP.FIELD` | A field of the `output` of an earlier agent step that runs whenever the decision does. The field name cannot have a dot. |
| `files` | The files that the task has changed so far, a renamed file with both of its names. One file that fits is enough. |

`is` and `value` depend on what the field holds:

| Field holds | `is` | `value` |
| --- | --- | --- |
| Text and files | `contains`, `equals`, `starts_with`, `ends_with`, and the same with `not_` before. Capitals do not matter. | 1 to 512 bytes on one line |
| One of an `enum` of strings | `equals` | One of its values |
| `integer` or `decimal` | `equals`, `greater_than`, `less_than`, compared exactly, never as a float | A number in quotes, without an exponent |
| `boolean` | `equals` | `"true"` or `"false"` |

**A missing value.** An optional input or field without a value is neither a yes nor a no, not even for a `not_` rule. With `match: all` one rule that is not met still says no, and with `any` one that is met says yes. Otherwise the decision cannot tell, and it does not try the later paths. `unknown` says what happens then: `wait` (default) pauses the task until a person chooses the path with `goworker choose TASK PATH`, and the name of a path, or `else`, takes that one. An automatic approval never answers for the person. An empty text is a value. An agent whose answer a decision reads is told to leave out an optional field when it is not sure.

**Trying it.** `goworker config try FILE WORKFLOW DECISION --values '{"classify.kind": "invoice", "classify.amount": 1850}'` prints the path that a decision gives for some values, the rules it read, and what was missing. It needs no daemon and no agent. A field that you leave out is a missing value.

**Starting from one.** In the window, **Workflows**, **+ New workflow** has a template with a decision, **Answer support mail**. [examples/check-invoice.yaml](../examples/check-invoice.yaml) has one that compares an amount.

**Rounds.** A task takes a decision once. When a review or an approval sends the work back, the later rounds keep the path, so they run the same steps. If the rules would now give another path, the event of the decision says so. To take another path, start the task again.

**What publication refuses.** A decision never takes a review away:

- An agent step that can edit needs an approval after it on every path to the end of the task, whatever the approval policy. The error is `REVIEW_MISSING`.
- A decision cannot leave only some paths with a check after an edit.
- An approval inside a path cannot have a less strict `policy` than the workflow.
- `revise` and `rework` name steps that always run before the step that names them, and `of` has at least one. An approval also shows the last step that ran before it.
- `cross_provider` holds against every editor that can come before.
- A workflow of a `task.submit` grant ends with an approval on every path.

A `judge` that is on another path did not run, so the approval waits for a person. The rules, the paths, `then`, and `unknown` are part of the workflow authority, and labels are not. A task that took a decision cannot be repinned to a revision that changes it.

### Approval steps and revisions

An approval can end in three ways: approve, reject, or request changes. Requesting changes sends the reviewer's feedback (nonblank, at most 8 KiB) back to the work. By default, the last agent step before the approval runs again and continues its stored provider session when available. Its prompt gets a "Reviewer feedback" section, which is data like the inputs and never changes tools or approvals. When a person asked for the changes, the later agent steps get their words too, so a reviewer does not ask again about what the person decided. The steps after it, including the check and its `max_fix_attempts` retries, run again, and a new approval opens for the new evidence. That approval lists only the revision's attempts.

`max_revisions` accepts an integer from 1 through 5 on an approval step. Omit it to allow 2. A request beyond the limit fails with `REVISION_LIMIT` and leaves the approval pending, so it can still be approved or rejected. An explicit `max_revisions` is part of the workflow authority, like `max_fix_attempts`. A workflow needs an agent step before the approval to accept change requests.

`revise` on an approval step names the earlier agent step that runs again when a reviewer requests changes. Use it when a read-only reviewer step sits between the implementation and the approval. The implementer receives the feedback, then every following step runs again in order before a new approval opens. The named step must be an agent step declared before the approval, which may be read-only. The field is part of the workflow authority.

When the named step completes on the way to its approval, the step's provider session is saved for change requests at the gate and for [review rounds](#review-rounds), but only when its profile has a positive `max_continues` and the step declares a handoff `output` (a positive `max_continues` already requires one). A revision resumes the conversation when the same member and profile run the step again. It starts a new conversation if either condition is missing or no matching session is available. A quota restart of the revised step also starts a new conversation.

### Risk-based approval

An approval step decides whether it needs a person. Its `policy` is `always`, `by_risk`, or `never`; a step without one takes the workflow's effective `rails.approval.policy`, which defaults to `by_risk`. `judge` names an earlier agent step whose typed handoff the gate reads:

```yaml
- id: review
  type: agent
  role: reviewer
  output:
    fields:
      - {name: verdict, type: string, required: true, max_bytes: 10, enum: [approve, changes]}
      - {name: needs_human, type: boolean}
      - {name: risk_reasons, type: string, max_bytes: 1000}
      - {name: findings, type: string, max_bytes: 4000}
- {id: gate, type: approval, of: [implement, review], revise: implement, policy: by_risk, judge: review}
```

| Field | Meaning |
| --- | --- |
| `policy` | `always`, `by_risk`, or `never`. Only on an approval step. Default: the effective `rails.approval.policy`. |
| `judge` | An agent step declared before the approval with an `output` that has a string `verdict` field. Its optional `needs_human` must be a boolean and `risk_reasons` a string. The field is part of the workflow authority. |

When a task reaches the approval, the hub reads the workspace patch and rates it against the stricter of the task's pinned rails and the active ones: the `paths` and `secrets` lists of both, and the lower of each `diff` limit. A rail narrowed after admission therefore applies at the next approval without failing the task.

| Level | Facts |
| --- | --- |
| block | A changed path matching `paths.deny`; an added line matching a secret pattern (`builtin` covers private keys and AWS, GitHub, Slack, Google, and `sk-` API keys); more changed lines than `diff.max_lines`; more deleted files than `diff.max_deleted_files`. |
| require | A changed path matching `paths.require_approval`; more changed lines than `diff.require_approval_over_lines`; a change that cannot be read as a patch. |
| elevated | A changed dependency manifest (`go.mod`, `go.sum`, `package.json`, lock files, `Cargo.toml`, `requirements.txt`, `pyproject.toml`, `Gemfile`, and similar); an empty change. |

A pattern without `/` matches the file name at any depth, as in `.gitignore`; `**` stands for any number of directories. Facts name the path and the rule, never the matched text.

The gate then decides in this order:

| # | When | Outcome |
| --- | --- | --- |
| 1 | A block fact | Never approved automatically. While the approval allows revisions (`max_revisions`), the hub requests changes itself with the blocking facts as feedback, and a later review learns what was blocked. After that, or at once when every changed path matches `paths.deny`, the approval waits for a person, marked `rail_blocked` in the inbox, and approving it needs a written reason. |
| 2 | A require fact | A person decides. |
| 3 | The judge sets `needs_human: true`, or its `verdict` is not `approve`. Without a `judge`, the same holds for any step in `of` whose handoff says so. | A person decides. Review rounds (`rework`) run before the approval, so a `changes` verdict reaches it only when the rounds are spent. |
| 4 | `policy: always` | A person decides. |
| 4 | `policy: by_risk` | Approved automatically when there is no elevated fact, the last check step before the approval passed on the reviewed workspace, and either the judge approves or, without a judge, the run was confined. Otherwise a person decides. |
| 4 | `policy: never` | Approved automatically. |

A run is confined when every agent step before the approval runs without network access and without effect tools, every step that can edit declares `touches` or `touches_input`, and every changed path is one of those paths or under one ending in `/`.

An automatic decision goes through the same checks as a person's: the hub opens the approval with its subject hash, records `approval_auto`, and then approves with the reason `auto:POLICY` or requests changes, re-checking the workspace snapshot and the approval step's authority. An approval leaves the work on the task branch `goworker/TASK`; only [`git.integrate`](#delivery-into-a-branch) takes it further without a person. An approval left to a person shows the reasons in `GET /approvals`, `GET /inbox`, `goworker inbox`, and the desktop decision panel. A person may approve a change that the rails block once the hub can no longer send it back: the approval needs a written reason (`goworker approve TASK --reason "..."`, or the reason box in the desktop) and records `approval_forced` with the blocking facts first. Approval never happens across a block automatically.

The gate uses the stricter of the policy in the task's pinned configuration and in the active one, so publishing a stricter policy applies to admitted tasks without failing them. A less strict policy, on the step or through the rails, needs `--yes` and is reported as `rails/WORKFLOW/PROJECT/steps.STEP.policy`. `policy` stays out of the workflow authority; `judge` is part of it.

### Review rounds

`rework` on an agent step sends an earlier step's work back automatically when the step's handoff gives a chosen verdict, before a person sees it:

```yaml
- {id: implement, type: agent, role: implementer, check: true}
- id: review
  type: agent
  role: reviewer
  output:
    fields:
      - {name: verdict, type: string, required: true, max_bytes: 10, enum: [approve, changes]}
      - {name: findings, type: string, max_bytes: 4000}
  rework: {step: implement, when: {field: verdict, equals: changes}, max_rounds: 2}
- {id: gate, type: approval, of: [implement, review], revise: implement}
```

| Field | Default | Meaning |
| --- | --- | --- |
| `step` | required | The agent step that runs again. It must be declared earlier and always run before this one. It can be read-only, such as a draft that is written until it is good. |
| `when.field` | required | A string field of this step's `output` with an `enum`. |
| `when.equals` | required | The `enum` value that asks for another round. |
| `max_rounds` | `2` | Rounds allowed for the step in the task, from 1 to 5. |

When the step completes with `when.field` equal to `when.equals` and rounds remain, the task goes back to `step`. That step runs again with the handoff's `findings` field (or `summary` when `findings` is empty, or else the whole handoff) as reviewer feedback, the same "Reviewer feedback" section that a person's change request adds, and every following step runs again in order, including checks and their repairs. The reviewing step then also receives its own earlier findings, to check those first. When `step` is the `revise` target of the next approval, the round resumes the saved provider session like a change request at that approval. The next approval lists only the last round's attempts. Any other value, or a handoff that leaves the field out, moves on as usual.

In the window, the editor of a workflow is a graph, and a round is a dashed line that goes back. Click the round arrow of a step to choose where it goes back to, or drag it to that step, or choose **Go back to** in the settings of the step. A step without an answer to decide it gets `verdict` and `findings`. The line of an approval is its `revise`, and the one of a check, its repairs.

The rounds used are counted for the task and step, across attempts, pauses, restarts, and change requests at the approval. When they are spent, the task moves on to the next step even if the verdict still asks for changes. An approval then shows that verdict and the findings, so a person sees that the reviewer still asks for changes. `rework` is valid only on an agent step without `wake`. The field is part of the workflow authority.

### Input definitions

| Field | Required | Meaning |
| --- | --- | --- |
| `type` | yes | `string`, signed 64-bit `integer`, `decimal`, or `boolean`. A `decimal` is an exact number with an optional fraction, such as `1000.50`: at most 32 characters, without an exponent. It is never rounded, and `1000.50` and `1000.5` are the same value. |
| `required` | no | Default `false`. |
| `description` | no | What to put here, in at most 200 characters. Whoever starts a task reads it, a person or another agent. |
| `max_bytes` | for `string` | Maximum UTF-8 size of the value, from 1 to 65536. Not allowed on other types. |
| `enum` | no | Up to 256 distinct allowed values for strings or integers. A string value is at most `max_bytes` long. Write integer entries as decimal strings such as `"42"`. Not allowed on decimals and booleans. |

Inputs are data. They are serialized as JSON values and never interpolated into commands, flags, paths, or environment variables. Input values do not change the profile, workspace, executable, tools, or approval rules.

### Tool steps

A `tool` step uses one [tool](#tools) once, without an agent and without tokens. The tool is one [made of code](#tools-made-of-code) or a `mail`; the other kinds are for agents.

```yaml
steps:
  - id: write
    type: agent
    profile: support
    prompt: Write the answer to the customer.
  - {id: review, type: approval, of: [write]}
  - id: tell
    type: tool
    tool: send_whatsapp
    with:
      phone: {from: input.phone}
      message: {from: write}
    on_failure: continue
```

`with` says what each input of the tool receives:

| Value | Meaning |
| --- | --- |
| `from: input.NAME` | An input of the task. |
| `from: STEP.FIELD` | A scalar field that an earlier agent, tool, workflow, or parallel step hands over. |
| `from: STEP` | The bounded answer of an earlier agent step, or its validated typed handoff. |
| `from: task.id` or `from: task.project` | The number or the project of the task. |
| `value: …` | Always the same value. |

Adapter status and diagnostic lines stay in the audit evidence. Whole-answer references keep any matching lines the agent wrote itself.

An input that is not in `with` takes the task input of the same name. The types must agree, and the step that is read must always run before this one. The inputs of a `mail` are `to`, `subject` and `body`, with several addresses separated by commas.

What the tool returns is the [handoff](#typed-handoffs) of the step: later agents read it in `from`, and a [decision](#decisions) reads it as `tell.message_id`.

`on_failure` is `stop`, the default, which ends the task with `tool_failed`, or `continue`. With `continue` the step also hands over `ok` and `error`, so that a decision can look at `tell.ok`.

A tool that acts outside is never repeated by itself. If the daemon stops while one runs, it takes too long, or the connection breaks after it began to send, nobody knows whether it did its work: the task ends as `interrupted` whatever `on_failure` says, and you decide. A failure before that, such as a server that does not exist or refuses the connection, sent nothing and follows `on_failure`. The step does not ask you first. To see and approve what goes out, use an [action](#actions). A workflow whose rails say `effects: deny` cannot have one.

### Actions

An `action` step does one thing with the result of the task: it merges the work, opens a pull request, or uses a [tool](#tools) such as a mail or a webhook. It asks a person first, and the approval is for that action alone, with the exact data that it will use. A workflow can have several, one after another.

```yaml
steps:
  - {id: write, type: agent, role: implementer}
  - {id: test, type: check}
  - id: pr
    type: action
    action: open_pull_request
    with:
      title: {from: input.task}
      body: {from: write}
      draft: {value: true}
  - id: tell
    type: action
    action: tell_team
    with:
      message: {from: pr.url}
    approval: never
    on_failure: continue
```

`action` names a tool [made of code](#tools-made-of-code), a `mail` or a `webhook` of the team, or one of these:

| Action | Takes | Hands over | Behavior |
| --- | --- | --- | --- |
| `merge` | `into`, `method` (`merge` or `squash`) | `into`, `commit` | [Delivers](#delivery-into-a-branch) the work into a branch, with the same check and rules as `goworker deliver`. Without values it uses the default target and method. The task branch stays. |
| `open_pull_request` | `title`, `body`, `into`, `branch`, `draft` | `url`, `number`, `branch`, `commit` | Pushes the task branch and opens a pull request with it. Without `title` it uses the title of the task, and without `into` the default target. If the branch already has an open pull request, it uses that one. |
| `ready_pull_request` | `pull_request`, its number or address | `url`, `number`, `commit` | Takes a pull request out of draft. |

The last two use the [GitHub CLI](https://cli.github.com) `gh`, installed and signed in for the user of the daemon. `open_pull_request` needs [`rails.git.push: allow`](#rails), which is off by default. It never forces a push. An action that finds its work already done goes on without repeating it, and `merge` and `open_pull_request` are left out when the task changed no files.

`branch` is the name that the work gets in the remote, such as `fix/login`; without it, that is the name of the task branch, which the local branch always keeps. The action refuses a name that Git does not accept, a protected branch, the branch that the pull request goes into, and a branch of the remote that this task is not known to have made. It also needs `origin` to push to a single address. If an earlier try was cut and nothing confirms that it made the branch, the action asks a person, even with `on_failure: continue`.

`with` works as in a [tool step](#tool-steps), and later steps read what the action hands over in the same way.

**When it asks.** `approval` is one of:

| Value | Meaning |
| --- | --- |
| `always` | Asks each time. It is the default. |
| `by_rule` | Asks when the rules in `ask_when` are met, and also when a value that they read is missing. |
| `never` | Acts without asking. |

```yaml
    approval: by_rule
    ask_when:
      match: any
      rules:
        - {field: review.amount, is: greater_than, value: "100"}
```

`ask_when` takes the `match` and `rules` of a [decision](#decisions), except the rules about changed files. With `by_rule` and `never` an action still asks when autonomy is paused, when it merges into a protected branch, when the rails need a person for the change that it takes, and when it failed.

**What you can answer.** Approve it, correct its data first, go on without it (`skip`), send the work back, or reject it, which ends the task. Some data names the thing that changes, such as the branch of `merge`, and cannot be corrected. A protected branch needs its name typed again. If the target is different when the action is about to run, for example because the pull request has new commits, it asks again.

**When it fails.** With `on_failure: stop`, the default, the task waits and asks about that action alone; what is done before it is not repeated. With `continue` it goes on and hands over `ok` and `error`. If nobody knows whether a tool did its work, because the daemon stopped, the tool took too long or the connection broke before the answer was complete, it asks whatever `on_failure` says, and you can also answer that it is `done`. An answer that breaks off settles nothing, whatever its status, and neither does a 5xx that is too long to read to its end (64 KiB), because a gateway may have sent it. A retry shows the last attempted data, including any corrections. You can approve those values or edit them again. Corrections survive a daemon restart. If the workflow's source data or the action's target changes before the retry runs, the action asks again with the updated proposal.

**Where it goes.** No later step may change files after `merge` or `open_pull_request`, and neither can be in a parallel branch. Work cannot be sent back to a step before an action that already ran. A workflow with either of them says itself where its work goes, so the daemon does not [deliver](#delivery-into-a-branch) it automatically and the window does not offer it.

### Sending work to another workflow

A `workflow` step starts tasks in another workflow. The daemon sends the work directly, without an agent or tokens for the send step. In the window it is [**+ Send to a workflow**](../desktop/README.md#sending-work-to-another-workflow).

```yaml
- id: split
  type: agent
  profile: reader
  output:
    fields:
      - name: tasks
        type: list
        required: true
        max_items: 20
        fields:
          - {name: title, type: string, required: true, max_bytes: 200}
          - {name: task, type: string, required: true, max_bytes: 8000}
- id: send
  type: workflow
  workflow: implement
  for_each: split.tasks
  with:
    task: {from: item.task}
    summary: {from: item.title}
  wait: true
  on_failure: stop
```

- `workflow` names a published workflow. Set `project` to send to a specific project. Otherwise the target must run on every project of the sending workflow, and the task uses its own project.
- Omit `for_each` to send one task. To send a batch, name a list field of an earlier agent step that always runs before this step. An empty list sends zero tasks.
- `with` uses the same sources as a [tool step](#tool-steps). In a batch, `item.FIELD` reads the current item. An input omitted from `with` inherits a declared input with the same name and type. Supply any remaining required inputs explicitly.
- An optional input or field cannot fill a required input of the target, because a task may come without it: make it `required`. `config validate` and `config apply` warn when a value can be larger than the `max_bytes` of the target input, or can be one that its `enum` does not have. Such a batch is refused when the step runs.
- The daemon validates the entire batch before its first admission. Identical requests from the same parent share a child task, including when a review sends the parent back through this step. Each child is subject to admission rails and start approval. The parent stays within its `children_per_objective` budget.
- The default `wait: true` frees the parent's execution place until the selected children finish. Any approval stays with its child. Cancelling the parent also requests cancellation of its unfinished waited-for children.
- The default `on_failure: stop` fails the parent if any child fails, is cancelled, is interrupted, or is rejected. The remaining children finish first. Use `continue` to inspect the results in later steps. With `wait: false`, the parent moves on immediately and leaves the children to finish independently. Omit `on_failure` in that case.

The waiting step hands over `total`, `succeeded`, `failed`, `ok` and a `tasks` list. Each entry includes `id`, `title`, `status`, `branch`, `result` and `reason`. The result is the child's last agent answer, with typed answers represented as JSON text. If its latest agent step sent a message and then failed, the result is that last message. Long results are clipped to keep the whole handoff within 64 KiB. Without `for_each`, the handoff also includes top-level `task` (the child ID), `status`, `branch` and `result`. A decision can read scalar fields such as `send.ok`. A step with `wait: false` hands over `total` and `tasks`, with only the ID and title of each child.

A workflow step may run inside a decision path. Launch routes can have at most three sends in succession and cannot cycle through workflow steps or `task.submit` grants. A circle that goes through a workflow step and a [`workflow` trigger](#triggers) is refused too, and the message shows the route. A workflow named in a `task.submit` grant cannot contain a workflow step. Only agent steps can be named by `revise`, `rework` or `judge`.

### Parallel branches

A `parallel` step runs two to eight branches at the same time, each in its own workspace, and then puts their changes together. Use it for independent parts of one task that you know when you write the workflow. Use a [workflow step](#sending-work-to-another-workflow) when an agent decides how many parts there are, or when the work belongs to a workflow with its own inputs.

```yaml
- id: review
  type: parallel
  branches:
    - name: correctness
      label: Correctness
      steps:
        - {id: review-code, type: agent, profile: reader}
    - name: tests
      steps:
        - {id: review-tests, type: agent, profile: reader}
- {id: gate, type: approval, of: [review]}
```

- `name` is unique in the step. `label` is the title that people read; changing it does not change the authority.
- `steps` takes one or more steps of any type except `parallel`. Their IDs are unique in the whole workflow, and they count toward its 64 steps. Sends inside a branch count toward the three in succession.
- `on_failure` is `stop`, the default, or `continue`.
- A parallel step can be in a path of a decision.

**What a branch can read.** The inputs of the task, its own earlier steps, and the steps that always run before the parallel step. Name the latter in `from`: an agent step without `from` gets only the evidence of its own branch. A branch never reads another branch. `of`, `revise`, `rework` and `judge` stay on one side: they cannot name a step of a branch from outside, or one outside from a branch.

**What later steps can read.** Only the parallel step: `from: [review]`, `of: [review]`, or `review.ok` in a decision. A step that names one inside a branch is refused, and the message says which name to use. The step hands over the same fields as a [workflow step](#sending-work-to-another-workflow) that waits for a batch, and each entry of `tasks` also has `branch_name`.

**Reviews and checks.** When a branch edits files, every way to the end of the workflow needs an approval, inside the branch or after the join. An agent step that needs a check has it in its own branch or after the join. `cross_provider` looks for the editor in its own branch. A reviewer with `cross_provider` after a parallel step whose branches edit is refused, because there is no single editor to compare with.

**How it runs.** Each branch is a child task on the configuration revision of the parent. It starts from the files as the parent has them, including changes that are not committed, but without the files that Git ignores. The [setup command](#projects) runs in each branch that needs it. A branch does not wait for start approval, is not delivered by itself and starts no triggers; its work goes on with the parent. If a review sends the parent back to a step before the parallel step, the branches run again.

When a new configuration changes what a branch is allowed to do, that branch pauses like any task. You can move it alone to the new configuration while that one still has the branch. Otherwise, cancel the parent and submit it again.

**The join.** The parent gives up its slot while it waits. When all branches have ended, the changes of those that succeeded are combined in the order of the file. With `stop`, a branch that did not succeed fails the parent once the others have ended. With `continue`, the parent goes on without its changes.

The join refuses, also with `continue`, in these cases:

- Two branches change the same part of a file. The parent fails with `branch_conflict`, the names of the files and the Git branches that keep the work. Its workspace stays as it was. When the parent succeeds, the Git branches of the joined work are deleted.
- A branch changes a submodule.
- A file that Git ignores in the parent's workspace is where a branch adds one. It is not overwritten.

If one branch adds a file and another adds a rule to `.gitignore` that covers it, the file stays in the workspace but is not in the evidence, so the review does not show it.

**Limits.** Branches take slots like any other task, so `max_slots`, the `max_parallel` of the project and that of the team members decide how many run at once. `config validate` and `config apply` warn when `max_slots` or the `max_parallel` of the project is 1, because the branches then run one after another. Agents at the same time use more memory: keep `max_slots` low on a small computer. They need Git 2.41 or later; with an older one, the step fails before any branch starts.

In the window, the editor of a workflow adds one with **+ At the same time**, and the template **Review from several angles** starts from one.

### Typed handoffs

An agent step can declare `output:` to hand later steps validated data instead of free text. `output.fields` is a list of fields with `name`, `type`, `required`, `max_bytes` (strings), and `enum`, following the rules of [input definitions](#input-definitions). `output.max_bytes` bounds the whole handoff: default 16384, at most 65536. `output` is an error on other steps; a [tool step](#tool-steps) hands over what its tool returns. Its fields and limit are part of the workflow authority.

An output field of type `list` holds an array of objects. It requires `max_items` from 1 to 50 and `fields` declaring scalar fields for each item. An item field follows the same rules as a scalar output field. Lists are available to later agents and to `for_each` on workflow steps. Workflow inputs, tool bindings, other `with` bindings and decision rules take scalar fields.

The step prompt ends with a generated line naming the fields. When the step succeeds, the daemon takes the last fenced block tagged `json` in the agent's final report, or the whole report if it is a JSON object. It must hold only declared fields that pass validation. The canonical JSON is stored as the step's `output` evidence. If the handoff is over the limit, the step fails with `handoff exceeds N bytes`. If it is invalid, such as one with a missing quote, the agent is asked once more for the object alone, from its own report and without tools. If that one is not valid either, the step fails with `handoff invalid: <first problem>`. The daemon stores the validated agent handoff in full.

A later agent step that lists the step in `from` (or follows it, when `from` is omitted) receives the handoff as a `handoff` JSON object in that step's evidence entry, in place of the report text.

```yaml
profiles:
  dev: {adapter: codex, access: edit_and_run}
  reviewer: {adapter: claude, access: read_only}
workflows:
  fix:
    projects: [backend]
    steps:
      - id: implement
        type: agent
        profile: dev
        prompt: Fix the issue.
        output:
          fields:
            - {name: summary, type: string, required: true, max_bytes: 2000}
            - {name: risk, type: string, required: true, max_bytes: 8, enum: [low, high]}
          max_bytes: 4096
      - id: review
        type: agent
        profile: reviewer
        prompt: Review the change against the summary and risk.
        from: [implement]
```

### Step continuation

A timeout starts a fresh conversation on the same provider and model. Editing steps get the original instructions and a reminder to continue from the workspace changes. If a continuation also times out and has left the workspace unchanged since the previous timeout, the step fails without another try. The timeout budget is separate from `max_continues` and survives a daemon restart. Usage from every invocation counts toward task budgets. If the step runs out of retries, increase the profile's `timeout` or split the task into smaller steps.

A positive `max_continues` opts the profile into same-session continuation. Every agent step using the profile needs a typed handoff with this field:

```yaml
output:
  fields:
    - {name: status, type: string, required: true, max_bytes: 10, enum: [done, incomplete]}
```

The first prompt, including one for a check fix or reviewer feedback, asks for the full declared handoff with `"status":"done"` when the work is complete. If work remains, the handoff object is `{"status":"incomplete"}`, or a handoff that is valid under the declared fields with `"status":"incomplete"`; both use the continuation budget. The object can appear on its own or in the last fenced JSON block. Every form uses the handoff byte limit and strict JSON parsing (a duplicate key is invalid), also without a continuation budget.

A profile with a positive limit requires a persistent session. Validation rejects it if `fresh_session: true` is set on the workflow or on any agent step using the profile. A zero limit keeps the usual typed handoff rules.

Codex and Claude Code keep opted-in conversations in their usual local session stores. Both adapters continue to disable their memory features. Codex omits `--ephemeral` on the first invocation and uses `exec resume` with the original sandbox policy on continuation. Claude Code omits `--no-session-persistence` and resumes by passing `--resume`. Both use the explicit provider UUID and pass the prompt on standard input. Antigravity resumes using its existing `--conversation` flag.

### Coordinator wakes

`wake` turns an agent step into a coordinator that runs in turns. The step launches child tasks through `task.submit`, then returns `next: wait` to park until they report, or `next: done` to continue with the next step. A parked task is `waiting`: it releases its slot, its team member, and its project reservation, so its children can run.

```yaml
- id: coordinate
  type: agent
  role: Coordinator
  wake: {on: [child_finished, child_failed, out_of_scope, approval_decided], batch: 2m, max_wakes: 12}
  output:
    fields:
      - {name: next, type: string, required: true, max_bytes: 8, enum: [wait, done]}
      - {name: notes, type: string, max_bytes: 8000}
```

| Field | Default | Meaning |
| --- | --- | --- |
| `on` | `[child_finished, child_failed, out_of_scope, approval_decided]` | Child events that wake the coordinator. `approval_requested` is also accepted. Events of other kinds are still shown at the next wake. |
| `batch` | `2m` | How long the oldest waking event waits for others, from 1s to 24h. A `child_failed` event wakes at once, and so does any event once no child is open. |
| `max_wakes` | `12` | Wakes allowed for the step, from 1 to 50. |

`wake` is valid only on an agent step, and the step's `output` must declare `next` as a required string with `enum: [wait, done]`. The wake settings are part of the workflow authority.

Each wake runs the step again in a new attempt and a fresh provider conversation. The prompt ends with a JSON data section that lists every child task with its current status, latest reviewer verdict, approval decision, and delivery branch, the child events consumed by this wake, and the `notes` field of the coordinator's previous handoff. Resubmitting an identical child returns the existing task. A wake that is due while the project's `max_parallel` reservations are all held waits with the reason `coordinator_wake_due` until a child frees one, so a woken coordinator never exceeds the limit. Queued tasks of the project wait behind it, so the coordinator runs before the rest of its queued children. Only a waiting coordinator, or a coordinator running a `wake` step, receives its children's events. When the wakes are spent, the coordinator keeps waiting with the reason `coordinator_budget_spent` instead of failing. It stays in the inbox for a person and does not wake, end, or time out on its own until it is cancelled. A coordinator that waits with no open children and no new events succeeds at the next tick. Open children keep it waiting however long they take, for example while a child waits for a long human approval; each child is bounded by its own approval timeout and limits.

### `approvals`

| Field | Required | Meaning |
| --- | --- | --- |
| `timeout` | no | Duration from `1s` to `720h` after which a pending approval expires and counts as a rejection. Default: `24h`. It is an alias of `rails.approval.timeout`. Setting both fails with `CONFLICT` at `approvals.timeout`. An invalid duration is reported at `approvals.timeout`. |

### Retention

`build_cache_max_bytes` limits what was compiled with Go for each project, once for its agents and once for its checks. Above it, the daemon removes what was used longest ago, at each run and before an agent or a check starts, but never from a cache in use.

The hub prunes old run data by itself: within a few minutes of the daemon starting and then every 24 hours. Each run removes what `goworker storage prune` removes with the same two limits, and skips the partial work that failed tasks saved, which can be the only copy of that work. Open, waiting, paused and interrupted tasks and the data of tasks still awaiting a decision are never touched. The daemon logs one line when a run removes something. A run never overlaps a manual prune: it waits for the next check.

```yaml
retention:
  max_age: 720h        # default
  max_bytes: 5368709120 # default, 5 GiB
  build_cache_max_bytes: 2147483648 # default, 2 GiB for the agents of each project and 2 GiB for its checks; 0 for no limit
```

| Field | Default | Meaning |
| --- | --- | --- |
| `max_age` | `720h` | Go duration. Data of finished tasks older than this is removed. |
| `max_bytes` | `5368709120` | Then the oldest data of finished tasks is removed until the artifacts fit this many bytes. |

A field you leave out takes its default. `0s` or `0` turns that limit off, and setting both to zero turns automatic pruning off. Negative values are rejected. Changing `retention` needs no authority confirmation and never pauses a task. A manifest without the block keeps its canonical form.

### Rails

Rails are the guardrails of a workflow on a project. Set them at the top level (`rails`), on a project (`projects.ID.rails`), or on a workflow (`workflows.ID.rails`). All fields are optional.

```yaml
rails:
  approval: {policy: by_risk, timeout: 72h}
  git:
    protected_branches: [master]
    integrate: {into: [develop], method: merge, require_check: true}
    push: deny
    force_push: deny
  paths: {deny: [".github/workflows/**", "**/*.pem", ".env*"], require_approval: ["internal/storage/**", "go.mod"]}
  diff: {max_lines: 3000, require_approval_over_lines: 600, max_deleted_files: 10}
  secrets: {patterns: [builtin]}
  ceilings: {access: edit_and_run, network: false, effects: deny}
  commands: {deny: ["git push*", "git reset --hard*", "rm -rf*"]}
  budgets: {tokens_per_day: 8000000, tasks_per_day: 40, children_per_objective: 20, wakes_per_objective: 12}
  criteria: "Ask a human for schema, auth, security, public API or dependency changes."
```

| Field | Values |
| --- | --- |
| `approval.policy` | `always`, `by_risk`, or `never`. Default: `by_risk`. An approval step's own `policy` replaces it; see [risk-based approval](#risk-based-approval). |
| `approval.timeout` | Duration from `1s` to `720h` after which a pending approval expires and counts as a rejection. Default: `24h`. `approvals.timeout` is an alias. |
| `git.protected_branches` | Branch names that `git check-ref-format --branch` accepts, using letters, digits, `.`, `_`, `/`, and `-`. Always includes the built-in `main` and `master`. |
| `git.integrate` | `into` (required, branch names), `method` (`merge` or `squash`, default `merge`), and `require_check` (default `true`). Work of succeeded tasks is delivered into the first branch of `into`; see [delivery into a branch](#delivery-into-a-branch). Without it, the work stays on the task branch. |
| `git.push`, `git.force_push` | `allow` or `deny`. Default: `deny`. |
| `paths.deny`, `paths.require_approval` | Repository-relative glob patterns, without a leading `/` or `./`, `..`, or a trailing `/`: a directory is `secrets/**`. `deny` always includes the built-in `.github/workflows/**`, `.env*`, and `**/*.pem`. |
| `diff.max_lines`, `diff.require_approval_over_lines`, `diff.max_deleted_files` | Integers from 1 to 1000000. No limit by default. A moved or renamed file does not count as deleted. |
| `secrets.patterns` | `builtin` or regular expressions. Always includes `builtin`. |
| `ceilings.access` | Highest profile `access` a workflow may use: `read_only`, `edit`, or `edit_and_run`. |
| `ceilings.network` | `false` forbids profiles with `network: true`. |
| `ceilings.effects` | `deny` forbids profiles granted a tool with `effect: true`. `allow` is accepted and sets no limit. |
| `commands.deny` | Command prefixes, such as `git push*`. An entry is not blank and has no leading or trailing space. |
| `budgets.tokens_per_day`, `budgets.tasks_per_day`, `budgets.children_per_objective`, `budgets.wakes_per_objective` | Positive integers, at most 1000000000 for `tokens_per_day`, 10000 for `tasks_per_day`, 1000 for `children_per_objective`, and 50 for `wakes_per_objective`. No limit by default. The last two lower `max_children` of the tool and `max_wakes` of the step; they never raise them. The two daily budgets do not replace each other across levels; see [daily budgets](#daily-budgets). |
| `criteria` | Guidance text of at most 4 KiB. It grants nothing. |
| `inherit_defaults` | `false` drops the built-in entries of `git.protected_branches`, `paths.deny`, and `secrets.patterns`. Default: `true`. Built-in scalar defaults still apply. |

Each rails list (`protected_branches`, `into`, `paths`, `secrets.patterns`, `commands.deny`) has at most 128 entries. An entry is a nonempty single line of at most 512 bytes, and it appears once in its list.

**Inheritance.** The effective rails of a workflow on a project merge the top level, the project, and the workflow, in that order. Lists (`protected_branches`, `paths`, `secrets.patterns`, `commands.deny`) are the union of every level, so lower levels can only add entries. A scalar, such as a limit, a ceiling, `approval.policy`, or the whole `git.integrate` rule, takes the value of the lowest level that sets it. The built-in entries of `git.protected_branches`, `paths.deny`, and `secrets.patterns` are added to the configured entries, so setting `paths: {deny: [x]}` keeps `.env*` and the other built-in patterns. Only `inherit_defaults: false` drops them; like a scalar, the lowest level that sets it wins. A scalar that no level sets takes its built-in default. The daily budgets are the exception: every level's limit holds.

**Checks at publication.** Validation rejects, with `RAIL_CEILING`, a workflow whose effective rails forbid a profile one of its agent steps uses, directly or through a role member: `access` above `ceilings.access`, `network: true` under `ceilings.network: false`, or an effect tool under `ceilings.effects: deny`. It also rejects `git.integrate.into` naming a protected branch. Revisions already stored stay loadable.

**Confirmation.** Rails are not part of workflow authority, so changing them never fails or supersedes admitted tasks. A publication that widens the effective rails of an existing workflow on a project needs `--yes` and reports `rails/WORKFLOW/PROJECT/FIELD`, for example `rails/fix/backend/paths.deny`. Widening means removing a list entry, setting `inherit_defaults: false` (reported as `inherit_defaults` together with the lists that lose built-in entries), raising or removing a limit or ceiling, changing `approval.policy` from `always` toward `never`, lengthening `approval.timeout`, allowing `push` or `force_push`, setting `network` from `false` to `true` or unset, or adding integration targets or dropping `require_check`. Narrowing publishes without `--yes`. Changing `criteria` needs no confirmation.

**Runtime.** The hub uses `approval.timeout` for each workflow's approvals and `approval.policy`, `paths`, `diff`, and `secrets` at each approval step; see [risk-based approval](#risk-based-approval). The daily budgets apply while tasks run and `paths.deny` also applies at admission; see below. `git.protected_branches` and `git.integrate` apply when work is [delivered into a branch](#delivery-into-a-branch). `git.push` applies when a configuration is published. The other rails are validated, inherited, reported by `config validate --json`, and covered by the confirmation rules. `git.push: allow` lets an [`open_pull_request` action](#actions) push the task branch. Nothing else pushes, and nothing ever forces a push.

#### Delivery into a branch

A task that succeeds leaves its work on the local branch `goworker/TASK`, or `goworker/TASK-2` and so on when the project already has a branch of that name. A delivery brings that work into another local branch and then deletes the task branch. It starts in one of two ways:

- **By hand**, with `goworker deliver TASK`, `POST /tasks/{id}/deliver`, or the desktop button. The target is `--into`, else the first branch of `git.integrate.into`, else the branch the task's workspace started from. A person may name any branch; a [protected one](#protected-branches) must be confirmed by name.
- **Automatically**, when the task succeeds and both its pinned rails and the active ones have `git.integrate`. The target is the first branch that both rules list, and the check runs if either rule requires it. While [autonomy is paused](#autonomy-pause) nothing is delivered automatically, and a delivery that is running its check stops before it moves the branch. The hub does not catch up on resume; deliver those tasks by hand. If the daemon stops or dies during an automatic delivery, the next start delivers the work again from the current tip of the target, under the rules of that moment: if the rule was removed or autonomy is paused, the delivery fails with that reason. It resumes at most three times, so a check that kills the daemon does not repeat forever; after that the delivery fails. A delivery that a person asked for is not resumed: it fails and the person repeats it.

A delivery merges first and touches the target last:

1. It builds the merge commit without any checkout. `merge` keeps the task's commit as a parent; `squash` adds the work as one commit. The commit uses the project's Git identity. See [Commit messages](#commit-messages).
2. It runs the project check, then `check.lint`, on the merged work in a temporary workspace. With `git.integrate`, `require_check` decides whether it runs; without the rule, or into a protected branch, it runs when the project has a check. The check counts toward `check.max_parallel`.
3. It moves the branch only if the branch is still where the merge started. If it moved meanwhile, the delivery merges and checks again, up to three times.

These limits always hold:

- An automatic delivery never writes to a branch in `git.protected_branches`, pinned or active. No configuration allows it.
- If the target is checked out in any worktree, it is updated with a fast-forward. A tracked file with uncommitted changes makes the delivery fail with its path, and so does a new file of yours with the name of one that the work brings. Other new files stay as they are. Nothing is stashed, reset, or overwritten.
- Deliveries into one repository run one at a time.

When a delivery fails, for example on a conflict or a failed check, the target and the task branch stay as they were and the task stays `succeeded`. The failure is recorded as `delivery_failed` with its reason and conflicting files, and the inbox lists it with the command to try again. `goworker handle TASK --note "..."` dismisses it. Finished work that nobody delivered is in the inbox too, under `ready`. Repeating a finished delivery returns the recorded result. Work that the target already contains counts as delivered.

`--dry-run` only says whether the work merges and the target can move. It does not run the check, records nothing, and needs no confirmation. Deliveries need Git 2.38 or later.

##### Commit messages

The task's commit, and the one a `squash` adds, has one line: the task's summary or, without one, the first line of its main text input, cut to 72 characters. A merge commit reads `Merge "Fix the login form"`. There is no body and no board or task ID, so the shared history shows nothing internal; only a task without any text input falls back to its workflow and ID. The daemon's events keep the link: `goworker list --commit COMMIT` finds the task of a delivered commit or of the commit on its task branch, by full or abbreviated ID.

##### Protected branches

A person may deliver into a protected branch by repeating its name. `goworker deliver TASK` asks for it on a terminal, once the work is known to merge; without a terminal it needs `--confirm-protected BRANCH`. The desktop dialog enables **Deliver** when the name matches, and the API takes `confirm_protected`. Without the exact name the delivery is refused with `RAIL_BLOCKED`. The project check then always runs, whatever `require_check` says; if the project has none, the confirmation says that nothing was tested. The limits above still hold, and the `delivered` event records `protected: true`.

#### Daily budgets

`budgets.tokens_per_day` and `budgets.tasks_per_day` bound what runs in one day. A day is the local calendar day of the daemon. Each level counts its own work: the top limit counts everything, a project's limit counts that project, and a workflow's limit counts that workflow on any project. A task needs room under every limit that applies to it, in both its pinned configuration and the active one, so a lower level can only tighten. Removing or raising the limit of a level needs `--yes`, even when the same number moves to another level.

- `tokens_per_day` counts the input and output tokens recorded for agent steps that started today. Unknown counts add nothing, and an invocation that is already running finishes.
- `tasks_per_day` counts the tasks that started today. A task that already started is not stopped by it.
- A new task over a budget is still admitted and stays `queued` until there is room. A later task that no spent budget applies to can start before it.
- A running task that would start another agent invocation is paused with the reason `budget` until the start of the next day, keeping its workspace. Like a provider pause it keeps its project reservation. Raising the limit does not resume it earlier.
- `budget_exhausted` records `scope` (the budget), `level` (`all`, `project/ID`, or `workflow/ID`), `limit`, `used`, and `resume_at`, on the paused task or, for queued tasks, once per spent budget without a task.

#### Admission rails

A submission is refused with `RAIL_BLOCKED` when an agent step that can edit declares, in `touches` or `touches_input`, a path that the effective `paths.deny` matches. It applies to operator, trigger, coordinator, and workflow step submissions. Steps that only read are not checked, and a declared directory is refused only when the directory itself matches, as with `.github/workflows/`; the approval gate still checks every changed path. A refused trigger, coordinator, or workflow step submission records `rail_blocked_admission` with `reason` `paths_deny`, a `detail` sentence, and `facts`; the trigger drops that item, and a coordinator or workflow step records the event on its task. Which workflows run on which project is set by `workflows.ID.projects`, and profile ceilings are checked at publication.

#### Autonomy pause

`goworker autonomy pause [--reason TEXT]` stops what the daemon does without being asked, and `goworker autonomy resume` allows it again. The setting survives a restart. While it is on:

- The approval gate takes no automatic decision: every approval waits for a person, and it stays with a person after the resume.
- Waiting coordinators are not woken or ended. Their events stay in the mailbox.
- Triggers are not polled and admit nothing, and a manual `triggers fire` is refused with `AUTONOMY_PAUSED` so the caller can send it again. Cursors and pending slots are kept; schedules then follow their `catch_up` setting, as after any time the daemon was off.
- A running coordinator step cannot launch child tasks: its `task.submit` call is refused with `AUTONOMY_PAUSED` and a message that tells it to stop launching work and return `next: wait` (or finish). The refusal records `rail_blocked_admission` on its task with `reason` `autonomy_paused`. No child is admitted once the pause has returned.

- A new task of a workflow with a coordinator step is refused with `AUTONOMY_PAUSED`, also when a person submits it, because it could not launch anything.

Other submissions, approvals, and actions by a person still work, including resubmit and recover, and tasks that are queued or running continue. Use `goworker pause` to stop dispatch too. `GET /hub` reports `autonomy_paused`, and the inbox lists it first.

#### Start approval

`goworker start-approval on` makes every new task that no person asked for wait before it starts, and `goworker start-approval off` lets them start by themselves again. In the window it is the switch at the top of **Tasks**. It is off by default, survives a restart, and only a person can change it. While it is on:

- A task that an agent, a trigger, or a scoped token creates is `paused` with the reason `start_approval`. It holds no place of its project, so the rest of the work goes on.
- A task that you create, resubmit, or start by hand from a trigger is queued at once.
- `goworker approve TASK` queues it, and `goworker reject TASK --reason TEXT` ends it as `rejected`. A coordinator reads the reason, so it can launch a better one. Until you answer, it sees `waits_for: start_approval` on that task and keeps waiting.

Turning it off starts none of the tasks that already wait: each one still needs your answer.

## Example: simulated agent

The fake adapter returns deterministic typed placeholder handoffs for agent steps with an `output` schema. String fields use the first enum value or `fake`; number and boolean fields use `0` and `false`.

A minimal hand-written manifest without credentials. The [example with the simulated agent](OPERATING.md#example-with-the-simulated-agent) generates a fuller one with `goworker init`. The `root` path must be an existing Git repository with a commit. The fake agent edits no files, so its step needs `allow_empty: true`.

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
    access: edit
    network: false
workflows:
  demo:
    projects: [sandbox]
    inputs:
      issue: {type: string, required: true, max_bytes: 2000}
    steps:
      - {id: implement, type: agent, profile: fake-dev, allow_empty: true}
      - {id: test, type: check}
      - {id: review, type: approval, of: [implement, test]}
approvals:
  timeout: 24h
```

## Project instructions

When a conversation starts, GoWorkerAI supplies the project's committed instructions to Claude Code, Codex, and Antigravity.

- It reads the first available file in this order: `CLAUDE.md`, `.claude/CLAUDE.md`, `AGENTS.md`. It also follows `@path` imports such as `@AGENTS.md`. It skips imports outside the repository or inside code, and only follows symlinks within the repository.
- It reads the files from the task's starting commit, including when an agent reviews a branch or pull request. Commit changes to the instructions you want GoWorkerAI to supply.
- It applies the same limits to every provider: 32 KiB of rule text, up to 16 files, and up to 64 import lookups. The prompt names files whose text was cut or left out for size.
- Codex loads the root `AGENTS.md` directly from the workspace. Antigravity loads root `AGENTS.md` and `GEMINI.md` itself. GoWorkerAI leaves those files out of the respective prompts, including when a selected file or import links to the same file, while still following their `@path` imports. See [Antigravity CLI best practices](https://antigravity.google/docs/cli/best-practices/).
- GoWorkerAI sends the instructions only when starting a conversation. A continued conversation retains its existing context.

## Claude Code

The `claude` adapter runs the Claude Code CLI. It supports every `access` and `network` pair; `read_only` (the default) suits a reviewer.

```yaml
executables:
  claude: /opt/goworker/bin/claude   # optional; otherwise found on PATH

profiles:
  reviewer:
    adapter: claude
    model: sonnet                       # optional
    instructions: "Review the change in the assigned workspace. Do not edit files."
    access: read_only
    network: false
```

By default the step runs `claude -p --output-format stream-json --verbose --permission-mode dontAsk --restricted --tools TOOLS --allowedTools TOOLS --disallowedTools OTHERS --strict-mcp-config --setting-sources user --no-session-persistence`, with the prompt on standard input, plus `--effort EFFORT` when the profile sets `effort`. `TOOLS` comes from the table above and `OTHERS` is every other tool of `Bash`, `Edit`, `Write`, `NotebookEdit`, `WebFetch`, `WebSearch`. `--restricted` confines `Read`, `Grep`, `Glob`, `Edit`, and `Write` to the workspace. `--strict-mcp-config` limits the run to direct servers granted to the profile. `--setting-sources user` ignores settings files inside the repository, which could otherwise add hooks or permission rules. `--restricted` ignores your own `~/.claude/settings.json` too, so your hooks do not run in agent steps. `--no-session-persistence` keeps the run out of your saved sessions. For `edit_and_run` the adapter also passes `--settings` with the command sandbox enabled, unsandboxed commands disabled, and the run failing if the sandbox cannot start; with `network: true` it allows all domains.

These options also keep Claude Code from discovering repository instructions, so the daemon supplies the [project instructions](#project-instructions). This discovery starts at the repository root and follows explicit imports. It skips automatic discovery of subfolder `CLAUDE.md` files, `.claude/rules`, and your own `~/.claude/CLAUDE.md`.

Reported usage counts cache reads and cache writes as input tokens, and includes the cost Claude Code reports. `goworker doctor` prints the CLI version and `auth`: `logged in (METHOD)`, `not logged in`, or `unknown`. It reads `claude auth status`, which spends no tokens and is never printed with the account name.

## Example: Codex profile

Replace the executable and repository paths for your installation. Use `goworker doctor FILE` to check the configured executable offline. Without a file, `doctor` reads the published configuration, or `goworker.yaml` of the current folder while there is none.

Doctor checks whether each project's folder exists, allows read and write access, and is the root of a Git working tree. It reports Git checks that time out. Each project row in JSON has `project`, `folder`, `status`, and a boolean `ok`. The daemon checks folders for the published configuration using its own filesystem and permissions. With an older daemon that lacks this check, doctor reads the published configuration and checks folders as the CLI user. It also checks as the CLI user for a named file or the local fallback, and notes that daemon access may differ. Project findings leave the exit status unchanged.

By default the adapter runs `codex -a never -c approval_policy="never" --disable memories --disable external_agent_memory_import exec --json --ephemeral --sandbox MODE [--model M] -`, with `-c model_reasoning_effort="EFFORT"` before `exec` when the profile sets `effort`, in the step workspace with the prompt on standard input. `MODE` is `read-only` or `workspace-write`, chosen by `access` and `network` as shown above; with `edit_and_run` and `network: true` the adapter adds `-c sandbox_workspace_write.network_access=true`. Codex rejects approval requests under `exec`, so a command that needs approval fails inside the run instead of waiting for a person. Codex may still print a warning about this on stderr.

The adapter reports each command Codex runs as a tool call with its result (exit code and clipped output), and file changes when Codex reports them as such. Edits made through shell commands appear only as commands. At the end of a turn it reports token usage: input, cached input, output, and reasoning tokens. Codex reports no cost, so cost stays unknown.

`goworker doctor` prints the Codex version and an `auth` field: `authenticated`, `not authenticated`, or `unknown (reason)` when `codex login status` cannot answer. The check spends no tokens.

```yaml
apiVersion: goworker/v1

executables:
  codex: /opt/goworker/bin/codex

projects:
  backend:
    root: /work/backend
    check:
      argv: [go, test, ./...]
      timeout: 5m

profiles:
  senior-dev:
    adapter: codex
    instructions: "Investigate the reported issue in the assigned workspace."
    isolation: none
    timeout: 20m
    access: read_only
    network: false

workflows:
  investigate:
    projects: [backend]
    inputs:
      issue: {type: string, required: true, max_bytes: 8000}
    steps:
      - {id: analyze, type: agent, profile: senior-dev}
      - {id: test, type: check}
      - {id: review, type: approval, of: [analyze, test]}

approvals:
  timeout: 24h
```

## Generated manifest: `goworker init`

`goworker init [--dir DIR] [--template basic|starter|coordinator] [--force]` writes `goworker.yaml` at the Git root that contains `--dir` (default: the current directory). It fails with Git's own message outside a Git repository, and it names a missing `--dir` separately. It fails if the file exists unless `--force` is set. `--force` replaces the file atomically (new file, then rename) and refuses a symbolic link or any non-regular file. It needs no daemon.

Every template sets the project and the check the same way:

- **Project.** The ID is the repository directory name, sanitized to the ID pattern, with a `project-` prefix when it starts with a digit or looks like a YAML scalar. `root` is the Git root.
- **Check command.** Detected from the first marker at the root: `go.mod` runs `go test ./...`, `package.json` runs `npm test` (or the `test` script with pnpm, Yarn or Bun, by the lock file), `uv.lock` runs `uv run pytest`, `pyproject.toml` or `pytest.ini` runs `pytest`, `Cargo.toml` runs `cargo test`. With no marker, the check is a placeholder that always fails and prints a reminder, so the check step cannot pass until you edit `check.argv`.

### Basic template

The default, `--template basic`, uses a `fake` profile for all three workflows. `fix-issue` (input `issue`) and `write-tests` (input `target`) run an agent, a check, and an approval. `review-only` (input `focus`) runs an agent and an approval. To run with Codex, uncomment the `codex` profile and change the workflow's `profile: fake` to `profile: codex`. Standalone manifests are available in [examples](../examples/README.md).

### Starter template

`--template starter` writes a coordinator, an implementer and a reviewer. The reviewer splits work with a read-only profile. The coordinator for `big-goal` has the `task.submit` grant. On first run the window offers a **Sample team**, which has those roles and a designer, or **Empty**, which opens **Team** so you can build the setup yourself. `init` looks for `claude` and `codex` on `PATH`. With both, Claude Code implements, and Codex reviews and coordinates. With one, it does everything. With neither, the team uses Claude Code and `init` prints a warning.

| Workflow | Input | Steps |
| --- | --- | --- |
| `implement` | `task`, and an optional `summary` as its title | Implementer with the project check, reviewer, approval. The reviewer can send the work back twice, and [judges](#risk-based-approval) the approval. |
| `review-pr` | `pull_request`, and an optional `summary` | The reviewer reads the changes of a [pull request or a branch](#starting-from-a-branch-or-a-pull-request), and you get what it found. |
| `split-task` | `task` | The reviewer writes independent tasks, then a workflow step sends each one to `implement` and waits for its result. |
| `big-goal` | `goal` | The coordinator launches up to three `implement` tasks and [wakes](#coordinator-wakes) as they finish, until it returns `next: done`. |

### Coordinator template

Use `--template coordinator` to generate a role-based team that fits the machine where `init` runs. `init` looks for `claude` and `codex` on `PATH` once. With both, the team has an implementer and a reviewer for each (`implementer-codex`, `implementer-claude`, `reviewer-codex`, `reviewer-claude`) and the `implement` workflow sets `cross_provider: true`. With only one, the team has one `implementer` and one `reviewer` on that CLI, every other member uses it too, and `cross_provider` is `false`: turn it on once a second provider has a reviewer. With neither, the team uses Claude Code and `init` prints a warning on stderr: install and sign in to an agent CLI before the first task. The generated `max_slots` and the project's `max_parallel` equal the number of team members (8 with both CLIs, 6 otherwise), so `goworker config validate` prints no warning. Profiles use the provider CLI's default model until you uncomment and edit `model`. A Codex implementer uses `edit_and_run`, the access level Codex requires for workspace writes.

| Workflow | Input | Steps |
| --- | --- | --- |
| `implement` | `brief` | Implementer, project check, reviewer on a different provider, approval. A `changes` verdict sends the work back to the implementer up to twice. The reviewer [judges](#risk-based-approval) the approval: with an `approve` verdict, a passing check and no elevated risk it is approved without a person, as in the desktop starter team. Change requests go back to the implementer. |
| `frontend` | `brief` | Frontend implementer, reviewer, approval, with the same rework and judge as `implement`. It has no check step, so a person always decides. |
| `simple` | `brief` | Helper, project check. |
| `design` | `brief` | Read-only design report. |
| `review` | `diff` | Read-only review of the supplied diff. |
| `coordinate` | `brief` | Read-only coordinator that queues up to five `implement` or `frontend` child tasks in the same project, passing `base_task` when one builds on another, and [wakes](#coordinator-wakes) as they finish until it returns `next: done`. It holds no slot while it waits. |

Every template passes `goworker config validate` without warnings. The coordinator template sizes its dispatch limits to the team (see [team sizing](#role-steps-and-member-queues)); lower them if you want fewer tasks at once.

## Validation

`goworker config validate FILE` runs offline and reports errors with a code and a path. It checks:

- Structure, types, unique keys and step IDs, and step references to earlier steps (see [Decoding rules](#decoding-rules)).
- Referenced profiles and projects exist.
- Input definitions and `max_bytes`.
- Path containment for `instructions_file`.
- Supported manifest values for adapter controls. Runtime checks also verify that the adapter accepts the settings and can find the configured executable.
- Rails values and ceilings (see [Rails](#rails)).

`goworker config validate FILE --json` adds `rails`, the effective rails of each workflow on each of its projects, keyed by workflow ID and then project ID, with defaults filled in.

A failed validation stores nothing.

## Publishing

`goworker config diff FILE` compares the file with the active configuration and publishes nothing. `config apply` shows the same on a terminal before it publishes. It names the tools, projects, profiles, members, workflows, steps, triggers, skills, rules and limits that were added, removed or changed, with the old and the new values:

```text
Changes compared with the active configuration 5d0c…:

Permissions and rules
  profile dev, access: edit -> edit_and_run
  rule diff.max_lines of workflow fix-issue: 400 -> 900
  workflows affected: fix-issue (on shop)

Everything else
  step implement of workflow fix-issue, prompt: "Fix it." -> "Fix it with the smallest change."

These unfinished tasks stop before their next changed step: t_0007
To take them along, publish with --repin. Or move one later with goworker repin TASK.
```

- What may run, what starts work by itself and a rule that lets more through come first. A stricter rule is in the second part.
- A secret is never shown, only that it changed. The names of [secrets](#secrets-of-tools) and variables are shown, because they are not the secret. Texts that look like a key, the value after a flag or a name such as `--token` or `API_KEY=`, and the user and the query of an address are left out as `(not shown)`. This is a help and not a guarantee: keep secrets out of the manifest.
- Long values are cut on the terminal, which says how much is missing. For a program, `config diff FILE --json` has them whole: `{active, changes, authority, stops, warnings}`, always with every key. [`POST /config/preview`](API.md#configuration-preview) has the meaning of each one.
- The comparison runs no code, so publishing can still find a problem in a new [tool made of code](#tools-made-of-code).

`validate`, `diff` and `apply` also warn, without refusing, when the file has something twice, as after a bad paste: two members, two tools or two agent steps of one list that are equal except for their name, a list with the same entry again, or a command that repeats part of itself.

`goworker config apply FILE [--expect REVISION|none|current]`:

1. Validates the manifest.
2. Reads `instructions_file` and skill folder contents and stores them in the revision.
3. Computes the digest of the normalized manifest.
4. Inside one transaction, checks that the active revision equals `--expect` (`none` means no active revision), then stores the revision, makes it active, and replaces the dispatch limits.

Without `--expect` the command behaves as `--expect current`, so the first publication needs no flag. An empty `--expect ""` is a usage error. `--expect current` is resolved by the CLI: it sends as `expected` the ID of the revision that the changes were compared with, or `none` when no revision is active. The daemon still compares inside the publish transaction, so a publish between the comparison and the write fails with `REVISION_CONFLICT`. Use an explicit ID in scripts that must publish over a specific revision.

If another apply changed the active revision first, the command fails with `REVISION_CONFLICT`. The winning revision stays active. Tasks already admitted keep their own revision.

After the first publication, review the reported authority changes before repeating `config apply` with `--yes`. Confirmation covers new or changed projects, new profiles or changes to their adapter, executable, access, network, or isolation, and new or changed execution authority for a workflow and project. Workflow authority includes ordered step IDs, types, profiles, role step settings and matching members, evidence references, fix attempt limits, and revision limits. [Rails](#rails), including the approval timeout, are not part of workflow authority; widening them needs `--yes` as described there. Skill contents and profile skill grants affect workflow authority. Changes only to instructions or prompts need no confirmation. Removing a project or workflow assignment can revoke authority for admitted tasks. A running task stops only before a step whose own authority changed; the confirmation error lists those tasks in `stops` and in its message, and each one waits for `goworker repin TASK` (see [Repin](API.md#repin)). `serve` can start with no active revision. Admission then fails with `NO_ACTIVE_CONFIG`.


On a terminal, `config apply` shows what changes and asks when something needs confirmation. Anywhere else it fails and `--yes` confirms. It also warns about tasks that are not finished and whose workflow the new file does not have: they cannot go on, not even with a repin, until a configuration has it again.

An increase in `max_slots` or a project's `max_parallel` requires `--yes`. For a first publication or a newly added project, the comparison starts from the default of 1. Review the reported entries `dispatch/max_slots` and `dispatch/project/<id>` before confirming.

Publication fails with `REVISION_CONFLICT` if `max_slots` is below the highest leased slot ID or a project's effective `max_parallel` is below its current reservation count. Removing a project restores its dispatch limit to 1. Tasks reserve their project while running, cancelling, awaiting approval, ready to resume, or paused for a usage limit. The store enforces these limits whenever a task claims a slot.

## Operator MCP server

`goworker mcp` serves a stdio MCP server named `goworker-operator` on the same daemon socket the CLI uses, so an MCP-capable coding assistant can submit and follow tasks as an external coordinator. Register it like any stdio server. For example, in a JSON `mcpServers` entry:

```json
{"mcpServers": {"goworker": {"command": "goworker", "args": ["--state-dir", "/path/to/state", "mcp"]}}}
```

Tools: `hub_status`, `inbox`, `next`, `team`, `workflows_list`, `triggers_list`, `trigger_run`, `task_submit`, `task_list`, `task_status`, `task_result`, `task_answer`, `task_report`, `task_diff`, `task_logs`, `task_wait`, `task_resubmit`, `task_repin`, `approvals_list`, `approval_show`, `approval_request_changes`, and `usage`. Results are compact JSON text. An assistant usually needs four of them: `workflows_list` says what the team can do, `task_submit` asks for it, `task_wait` with `until: attention` waits, and `task_result` has the answer. When the wait returns `answer_needed`, `task_answer` takes `id` (the `answer_task`), `number` and `answer`; with a [scoped token](SECURITY.md#scoped-tokens) only for the tasks that it asked for. `task_result` cuts a long text at 48 KiB. `task_list` returns the newest tasks first (default 20, at most 100). `task_status` includes per-step usage and the last 10 events. `task_report` returns the [task report](API.md#task-report). `task_diff` returns the change as a Git patch, 48 KiB at a time: while there is more it has `next_offset`, to pass as `offset`. `task_wait` takes `ids`, `until` (`terminal` by default, or `attention`), `any` and `timeout_seconds` (default 120, at most 600). It waits as `goworker wait` does and returns `{"timed_out":…,"tasks":[…]}` with each task's `id`, `status`, `reason` and `next_actions`; running out of time is a result with `timed_out` true, not an error. `task_resubmit` accepts terminal tasks only. `approval_show` takes the ID of an approval, or of a task with a pending one, and returns the approval hash and the step output and report it covers, each cut at 4 KiB. `approval_request_changes` takes feedback of at most 8 KiB and either `task` (its single pending approval, with its current hash) or `id` and `hash`. `inbox` returns what needs the operator with `next_actions` ([API](API.md)), and `next` returns its first item or `null`.

Deciding stays with a person. The server never exposes approve, reject, deliver, cancel, config apply, resume or recover, autonomy pause or resume, storage prune, or service control, and a call to one of those names returns an error that says it is human-only. The command exits with status 2 inside an agent step, where `GOWORKER_AGENT_TOKEN_FILE` is set. That check is a guardrail, not a security boundary.

## Approval commands

`goworker approvals show ID` takes an approval ID, or a task ID for its pending approval, and prints the approval on stdout: as text on a terminal, else as JSON. For a pending approval it also prints lines on stderr with the exact commands: `goworker approve ID --hash FULLHASH` and `goworker reject ID --reason "..."`. Scripts that parse stdout are not affected. `goworker reject` fetches the hash itself. While the approval has revisions left, it also prints `revisions: N of M requested` and the `goworker request-changes ID --hash FULLHASH --feedback "..."` command. `goworker request-changes ID --hash HASH` takes the feedback from `--feedback TEXT` or `--feedback-file FILE` (`-` for stdin), exactly one of them. `approve`, `reject` and `request-changes` also accept a task ID in place of the approval ID and use the pending approval's current hash. `--hash` may be a prefix of at least 12 characters; any other mismatch exits with code 4. `approve TASK` without `--hash` asks y/N on a terminal and requires `--hash` otherwise. `--feedback -` reads the feedback from stdin.

## Submitting

`goworker submit WORKFLOW --project PROJECT [--input FILE|-] [--key KEY] [--base TASK] [--acceptance TEXT]`

- `FILE` is a JSON object with one member per input. Use `--input -` for stdin or omit the flag to submit `{}`. The CLI accepts at most 64 KiB of input JSON.
- The daemon checks the workflow, the project membership, and every input against its definition. It rejects unknown members.
- An optional idempotency key can be at most 128 bytes.
- Admission stores the request, the pinned revision, `task_id`, and `seq` in one transaction, then replies.

Example request:

```json
{"issue": "The cancellation test leaves the task running."}
```

```text
goworker submit investigate --project backend --input request.json --key investigate-01
goworker watch t_0001
```

`goworker resubmit TASK [--cancel]` submits the source task's workflow, project, and inputs under the currently published revision. The source must be succeeded, failed, cancelled, interrupted, or paused. A paused source requires `--cancel` and is cancelled before submission. Publish the desired configuration first. The command prints the new task as `submit` does.

Resubmit does not reuse the original idempotency key or supply a new one, so each invocation creates a new task rather than deduplicating against the source. The normal `submit --key` deduplication behavior remains unchanged. If submission fails after cancellation, the source remains cancelled.

Task and approval IDs in examples are illustrative.

### Acceptance criteria

`--acceptance TEXT` (`acceptance` in the API, the operator MCP server, and `task.submit`) says what must be true for the work of a task to be accepted, one criterion per line, in at most 8000 bytes. It is optional, and works with every workflow.

- An agent that edits files is told that its work is done only when it meets every criterion. A read-only agent, such as a reviewer, checks them one by one and reports each one that is not met as a problem. A coordinator hands each child the criteria that it must meet.
- The criteria are instructions to the agents, not a check of the hub. Use a [check step](#workflows) for what a command can prove.
- `goworker status TASK` and the window show them. `resubmit` and `recover retry` keep them.

### Building on another task

`--base TASK` (`base_task` in the API, the operator MCP server, and `task.submit`) starts a task from the commit another task delivered, instead of from the tip of the project's branch. Use it when a task needs work that has not reached that branch yet.

- The base must be a succeeded task of the same project that changed files, and the project must still have its commit. Otherwise the submission is refused with the reason. An agent can only build on tasks of its own mission: those that descend from the same first task.
- The review shows only what the new task adds, because its evidence is measured from the base's commit. Its branch holds both, so delivering it into a branch also brings in the base's work if it is not there yet.
- The workspace has the base's work and nothing that landed on the project's branch since; the delivery merges the two.
- `resubmit` and `recover retry` keep the base.

### Starting from a branch or a pull request

With `starts_from`, a task starts with changes that someone already made, which is what a review needs:

```yaml
workflows:
  review-pr:
    projects: [sandbox]
    inputs:
      pull_request: {type: string, required: true, max_bytes: 300}
    starts_from: pull_request
    steps:
      - {id: review, type: agent, role: Reviewer, prompt: "Review the changes."}
      - {id: approval, type: approval, of: [review]}
```

It names a required string input. Its value is a local branch, a branch of the remote that the project already has, such as `feature` or `origin/feature`, or a pull request of the remote `origin`: its number, with or without `#`, or its address. For a pull request, GoWorkerAI asks the remote and fetches its commits, without adding a branch to the project. Git signs in with what it already has and never asks.

The workspace has the files of the last commit. The changes of the task are those since the point where the work left the base branch, or the branch that the pull request goes into, so the approval shows them. Agents get the same diff in `.git/changes.diff`, and are told to treat it as data. Work that no step changed further is not delivered: approving a review only ends it. If a step does change files, the delivery is one commit with the original changes and the new ones.

Such a workflow takes no `--base`. Changing `starts_from` requires `config apply --yes`.

## Error codes

### Manifest and input validation

`config validate` prints these codes with a dotted path, for example `workflows.fix.steps[2].of[0]`. Through the daemon they arrive inside `CONFIG_INVALID` (manifest) or `INPUT_INVALID` (task inputs). Codes are stable; messages may change.

| Code | Meaning |
| --- | --- |
| `IO` | The manifest or a referenced file cannot be read, or an `instructions_file` is not a regular file. |
| `SYNTAX` | The document is not valid UTF-8, YAML, or JSON, or it is empty. |
| `UNSUPPORTED_YAML` | Multiple YAML documents, anchors, aliases, merge keys, explicit tags, keys that are not plain strings, or scalars other than strings, booleans, integers, and null. |
| `DUPLICATE_KEY` | A key appears twice in one object. |
| `UNKNOWN_FIELD` | A field that the schema does not define. |
| `INVALID_TYPE` | A value has the wrong type, for example `[true]` where strings are expected. |
| `TOO_LARGE` | The document is nested too deeply or the stored snapshot exceeds its size limit. |
| `REQUIRED` | A required field or section is missing. |
| `INVALID_VALUE` | A value is out of range or inconsistent, for example `timeout` without `argv` or an empty argument. |
| `INVALID_ID` | An ID does not match the allowed pattern. |
| `INVALID_PATH` | A path is not allowed: wrong manifest extension, a relative path as the program of a check, a project root at `/`, or an `instructions_file` outside the manifest directory. |
| `INVALID_DURATION` | A duration cannot be parsed or is out of range. |
| `CONFLICT` | Mutually exclusive fields, such as `instructions` and `instructions_file`. |
| `UNSUPPORTED` | A setting that is not supported or that the adapter cannot enforce, such as native MCP, `container` isolation, `max_turns` on an adapter without turn limits, or an `access` and `network` pair the adapter rejects. |
| `UNSUPPORTED_API_VERSION` | `apiVersion` is not `goworker/v1`. |
| `UNKNOWN_ADAPTER` | A profile names an adapter the daemon does not support (`fake`, `codex`, `claude`, and `antigravity` today), or an executable override targets an adapter that takes none. |
| `UNKNOWN_PROJECT` | A workflow references a project that does not exist. |
| `UNKNOWN_PROFILE` | A step references a profile that does not exist. |
| `UNKNOWN_STEP` | A step references a step ID that does not exist. |
| `DUPLICATE_STEP` | Two steps in one workflow share an ID. |
| `FORWARD_REF` | A step refers to itself or to a later step. |
| `RAIL_CEILING` | A workflow's effective rails forbid a profile it uses, `git.integrate.into` names a protected branch, or an approval inside the path of a decision has a less strict policy than the workflow. |
| `REVIEW_MISSING` | An agent step can change files, and a path of a [decision](#decisions) reaches the end of the task without an approval after it. |
| `INPUT_INVALID` | An input is missing, has the wrong type, or exceeds `max_bytes`. |

### Daemon

See the [socket API](API.md#errors) for daemon errors and their CLI exit codes.

## Secrets

Keep credentials out of manifests and task inputs. The daemon stores normalized manifests, including materialized instructions, and task inputs. The fake adapter needs no credentials. For Codex, use the CLI's own authentication under `CODEX_HOME` or `HOME`. For Claude Code, sign in with the CLI (`claude auth login`); it reads its own credentials under `HOME`. `ANTHROPIC_API_KEY` and other provider variables are not passed to it. Child processes receive a limited environment.

Codex disables memories and external agent memory import. Claude Code disables auto memory. Codex uses `--ephemeral` and Claude Code uses `--no-session-persistence` by default. [Step continuation](#step-continuation) explains when profiles can opt into provider-managed session persistence.

A task starts a new provider conversation. Within a task, after a usage-limit pause or requested change, the daemon continues a conversation only for the profile that produced it, and only when the provider kept it: Codex and Claude Code keep none by default. Otherwise a new conversation goes on from the changes in the workspace, and is told that they are there. Set `fresh_session: true` on a workflow or an agent step to turn off continuation for that step. It then relies on workspace files, handoffs, and reviewer feedback.

### Empty and unfinished edits

An agent step whose profile has `edit` or `edit_and_run` access must change the workspace, because every workflow ends in approval or direct delivery of the diff. If the workspace diff against the task base is empty when the step ends, the task fails with `no_changes: the agent made no changes` and never reaches a later step, approval, or delivery. Set `allow_empty: true` on the step (agent steps only, default `false`; part of the workflow's authority, so changing it holds an admitted task for a repin before it runs the step) when an empty result is acceptable. An editing step that stays `{"status":"incomplete"}` after its profile's `max_continues` (including 0, and including a bare status reply when the schema requires more fields) fails with `incomplete`; read-only steps keep their own `status` values. The simulated `fake` agent edits no files, so the starter workflows from `goworker init` set `allow_empty: true` on its steps. Both failures add an `agent_error` event with a `reason` of `no_changes` or `incomplete`, so the desktop feed shows why the step stopped, in the desktop language.
