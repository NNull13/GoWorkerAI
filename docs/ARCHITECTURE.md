# Architecture

GoWorkerAI v2 runs workflow tasks through local agent CLIs. The daemon owns durable state and keeps running across client disconnects. The CLI is an operator client over a private Unix socket.

## Package boundaries

The desktop app builds as a separate Go module and talks to the daemon through the public client.

| Package | Responsibility |
| --- | --- |
| `cmd/goworker` | Composition root: wires concrete adapters and the hub (`wiring.go`), owns the state-directory lock, Unix socket, and daemon lifecycle (`serve.go`), and dispatches CLI subcommands (`main.go`). |
| `internal/cli` | Operator CLI commands, manifest config checks, `init`, `service`, `doctor`, and exit-code mapping. Receives concrete adapter wiring via `cli.Deps`. |
| `internal/cli/edit` | The changes that the CLI makes to one part of the published configuration: members, workflows, triggers, projects, connections and skills. It works on the JSON of the document; `internal/manifest` checks the result. |
| `internal/eval` | Evaluation of workflows: runs cases on a daemon, scores the work with hidden tests, and renders reports offline. |
| `internal/agentmcp` | The `goworker agent` client and its stdio MCP server for in-task tool calls, and the stdio MCP server of `goworker mcp` for operators. |
| `client` | Typed Go client for the Unix control socket and the source of its JSON request and response types. |
| `client/guide` | The guide that a person gives to their agent, for `goworker guide` and the window. |
| `client/repository` | Git root, project name, and language detection with its commands for a local repository, shared by `goworker init` and the desktop first run. |
| `internal/api` | HTTP adapter for the control socket. Handlers send mutations to the hub, use `storage.Reader` for queries, and map runtime records to `client` types. |
| `internal/hub` | Joins the modules below it: publishes the configuration, dispatches tasks, and starts and stops everything. Each module holds one responsibility and reaches the others only through what it is given. |
| `internal/hub/{intake,catalogs,budget}` | Admission of tasks with their target and pre-approval, the parsed configuration of each revision, and the budgets of the day. |
| `internal/hub/execution` | Runs the steps of a task: workspace, agents, checks, decisions, workflow sends, parallel branches, pauses and restores. `members` and `models` choose who runs a step, `prompts` writes what an agent reads, `output` stores what it reports, and `handoff` reads its answer. |
| `internal/hub/{checks,patch,slots}` | What a check printed, what a Git patch changes, and how many tasks and commands run at once. |
| `internal/hub/{approval,guard,evidence}` | Approvals with their automatic part in `approval/risk`, whether a task keeps the authority it started with, and what the steps of a task gave so far. |
| `internal/hub/actions` | The built-in actions of a workflow: what each one would change, and doing it once. |
| `internal/hub/{delivery,retention}` | Delivery of finished work and the end of a task, and the removal of old files and events. |
| `internal/hub/{control,autonomy,access}` | Pause, cancel, recovery and keep-awake; the switch of the automatic decisions; and the tokens and secrets. |
| `internal/hub/{coordination,sessions}` | When a coordinator wakes and what it reads, and the tool sessions of the agents at work. |
| `internal/hub/triggering` | Polls the triggers, starts their tasks, and tries them out. |
| `internal/hub/{providers,signals,reading}` | Use limits of the providers, who to wake when something changes, and what people read: logs, differences, usage and `reading/report`, the audit report of a task. |
| `internal/hub/toolbox` | The tools that a person writes: their drafts, their check, and what each one needs before it is on. |
| `internal/hub/{fault,statedir}` | The errors that a caller can tell apart, and the files of the state directory, read and written without following planted links. |
| `internal/hub/hubtest` | Starts hubs for the tests, with agents and workspaces that answer what a test tells them. |
| `internal/webhook` | The port that other programs send their requests to: who can reach it, how they prove the key, and its certificate. It follows the published configuration. |
| `internal/manifest` | Strict YAML and JSON loading, validation against caller-supplied adapters, canonical snapshots, and conversion to the workflow catalog. |
| `internal/workflows` | Workflow catalog, input validation, prompt composition, rails, decisions and the ways through a workflow. `workflows/authority` says what a configuration may do. |
| `internal/rules` | Exact numbers, and rules that compare a text, a number, or a yes or no, for the conditions of triggers and the decisions of workflows. A filter reads a missing value as an empty one; a strict reading answers that it cannot tell. |
| `internal/functions` | What a tool made of code says about itself: its inputs, outputs, keys and problems, and how its examples compare. It reads the code and never runs it. |
| `internal/triggers` | What every trigger source shares: the items it gives, their conditions, and the templates that turn an item into inputs. |
| `internal/triggers/{schedule,git,github,mail,webhook,finished,fire}` | One package for each kind of source: cron slots, commits on a branch, GitHub labels and pull requests, mail, requests of other programs, finished tasks, and starts by hand. They reach GitHub and mail servers through the ports `github.API` and `mail.Opener`. |
| `internal/triggers/github/gh`, `internal/triggers/mail/imap` | The readers behind those ports: the logged-in `gh` command line, and an IMAP client that only reads. |
| `internal/skills` | Skill values and front matter validation. |
| `internal/tasks` | Task, approval, revision, delivery, and audit event records, with typed states and task transitions. |
| `internal/agents` | The `Agent` port with its normalized `Event` stream, `Step`, `Result`, and `Usage`, the `ErrUncertain` error, the `Registry` that maps agent names to constructors, and the private installation of skills. It imports no implementation. |
| `internal/agents/{fake,command,codex,claude,antigravity}` | One agent per CLI. `fake` is scriptable and needs no credentials. `command` runs the configured checks. `codex`, `claude` and `antigravity` run the provider CLIs. Each speaks the normalized event contract. `internal/agents/internal/agenttest` holds their shared test helpers. |
| `internal/tools` | The tool broker, which checks grants and runs tools, and its input validation. `tools/hub`, `tools/mcp`, `tools/mail`, `tools/webhook`, `tools/script` and `tools/code` run the kinds of tool. `tools/code` also compiles and rehearses the ones that a person writes, behind the port `tools.Workshop`. |
| `internal/workspaces` | The `Workspace` port: isolated task files and diff evidence. |
| `internal/workspaces/git` | One Git repository per task, base commit, project instructions, diff evidence, delivery, and the push of a task branch behind `workspaces.Workspace`. |
| `internal/workspaces/github` | Pull requests, through the logged-in `gh` command line. |
| `internal/storage` | The `Store` and `Reader` ports, task `Request`, and store sentinel errors. |
| `internal/storage/sqlite` | SQLite revisions, FIFO admission, attempt fencing, approvals, and audit events behind `storage.Store`. |
| `internal/platform/process` | Process groups, SIGTERM-then-SIGKILL escalation, the environment allowlist (adapters add their own keys, for example `CODEX_HOME`), its own `ErrUncertain` that adapters translate to `agents.ErrUncertain`, and bounded output and logs shared by adapters. |
| `internal/platform/service` | The user service (systemd or launchd) behind `goworker service`. |
| `desktop` | Live view of the daemon with queue, events, approval evidence, and operator actions. `main.go` embeds `frontend/` (split into `app/` modules without a bundler) and wires `desktop/internal/daemon` (process launcher) and `desktop/internal/app` (local HTTP handler, live feed, and client-backed view state). |

- Keep domain rules and records independent of persistence, transport, and process execution. Keep SQLite queries and transactions in the store. The hub coordinates transitions and their side effects.
- Keep the public `client` independent of `internal/`. Preserve the [wire contract](API.md) across refactors.
- Define small interfaces where the consuming code needs them. Introduce an adapter boundary with its first use. Wire dependencies at startup and put shared code in a package named for its responsibility.

`cmd/goworker` is the only place that names concrete adapters. It wires the SQLite store, Git workspace, agent registry's constructor, and registry's manifest specs into the hub. It serves `api.NewHandler` on the control socket, runs the server of the webhooks beside it, and uses the same registry entries for manifest validation and `doctor`.

A daemon owns its private state directory through an exclusive process lock. It refuses a state directory that other users can open.

The daemon recovers orphaned attempts before it serves requests. The dispatcher fills the configured execution slots. Each worker runs the steps of its workflow in order. SQLite commits a state change and its audit events together, before a client gets success.

## Dependency rules

For imports between GoWorkerAI packages, apply these rules to production code.

1. Domain packages may import only the Go standard library, without the packages that reach files, processes, databases or the network. The workflow catalog also uses values from `internal/skills` and `internal/triggers`. The workflow catalog and the triggers share the rules of `internal/rules`. The parts of `internal/workflows` and `internal/triggers` may import their parent and each other. The skills package uses YAML for front matter.
2. Capability packages (`internal/agents`, `internal/tools`, `internal/workspaces`, and `internal/storage`) may import domain and platform packages.
3. Implementations below a capability package, and the readers of the trigger sources, may import their own parent, domain and platform packages, and the public `client`.
4. Configuration (`internal/manifest`) may import domain packages and use specification types from capability packages.
5. Application packages (`internal/hub`, `internal/api`, `internal/cli`, `internal/eval`, `internal/agentmcp`, and `internal/webhook`) may import domain, configuration, capability and platform packages, and the public `client`. `internal/api` and `internal/webhook` may also import the hub and its subpackages. An application package may import its own subpackages, such as `internal/hub/checks`, which may import each other but never it.
6. Platform packages (`internal/platform/...`) may import only the Go standard library.
7. The public `client` and its subpackages may import only the Go standard library.
8. The composition root (`cmd/goworker`) and the endurance program (`evals/endurance`) may import any package.

Shared test helpers under a capability's nested `internal/` directory may import their parent capability, domain packages, and `internal/clitest`, which writes the scripts that stand in for provider CLIs in tests. The desktop module uses the public client and cannot import core `internal/` packages.

A folder is a module with one responsibility, and it holds few files. When it grows past 16 source files, split it; three older packages have a higher limit, which can only go down.

`internal/archtest` enforces the package import rules using non-test imports, the size of a folder, and one test file for each source file. Classify new packages in the test as the layout changes. Each exception needs a reason. Remove its allowlist entry when the dependency is fixed.

## Extension boundaries

Apply these rules when extending the runtime. [Extending](EXTENDING.md) says what can be added and where each part goes.

- Agent adapters launch configured local CLIs, stream normalized events, and report bounded results. Keep provider flags and output parsing in the adapter. Keep workflow decisions in the runtime.
- Add an adapter as described in [How to add an agent](#how-to-add-an-agent). Its registry entry holds the manifest spec, the constructor and an optional `Version` for `doctor`. The spec says whether manifests may name the adapter. `command` stays internal.
- Keep capabilities and context explicit per profile and step. Pass validated inputs and the prior evidence a step needs.
- Keep external tool and MCP access behind the configured capability boundary.
- Route external events through normal, idempotent task admission. Keep effect payloads and results auditable.
- Apply the configured approval policy before a protected effect runs. Surface uncertain outcomes for reconciliation.

## How to add an agent

1. Create a package under `internal/agents`, for example `internal/agents/mycli`. Implement `agents.Agent`: report progress as normalized `agents.Event` values, put a non-zero exit in `Result.ExitCode`, and wrap `process` errors with `agents.FromProcess`.
2. Add one `agents.Entry` to `newRegistry` in `cmd/goworker/wiring.go`. Its `Spec` names the agent, says whether manifests may use it, and lists the access and network pairs it can enforce. `New` builds the agent and `Version` is optional.
3. Add the agent to the contract harness in `internal/agents/contract_test.go`. It runs the same expectations against every agent, using the fake CLIs in `internal/agents/internal/agenttest`.

## Task flow

```mermaid
stateDiagram-v2
  [*] --> queued: admission committed
  queued --> running: active slot available
  queued --> cancelled: cancel
  running --> awaiting_approval: checkpoint committed
  awaiting_approval --> ready: approve, request changes, or supersede
  awaiting_approval --> rejected: reject
  awaiting_approval --> failed: expire
  awaiting_approval --> cancelled: cancel
  ready --> running: new attempt
  ready --> cancelled: cancel
  running --> succeeded: workflow and cleanup complete
  running --> failed: step failed
  running --> cancelling: cancel
  cancelling --> cancelled: process and cleanup complete
  running --> paused: provider limit, login required, budget spent, step authority changed, path to choose, or question of an agent
  paused --> ready: resume time reached, resume after login, repin, path chosen, or question answered
  paused --> cancelled: cancel
  running --> waiting: coordinator returns next wait, or a step waits for its tasks or branches
  waiting --> ready: child events wake it, or the tasks of its step ended
  waiting --> succeeded: no open children and no events
  waiting --> failed: its step has no wake configuration
  waiting --> cancelled: cancel
  running --> ready: the daemon stopped
  running --> interrupted: uncertain outcome
  cancelling --> interrupted: termination or cleanup uncertain
```

Slots and reservations:

- Running and cancelling tasks hold execution slots, up to `max_slots`.
- Awaiting approval, ready and paused tasks release the slot. They keep their project reservation under `max_parallel`. A task that waits for a person to choose the path of a decision, or for the answer to the question of an agent, gives it up, and gets one again like a queued task.
- A task that waits for the tasks of a workflow step, or for the branches of a parallel step, gives up both. The branches take slots and reservations of their own.
- Both limits default to one.
- A role step waits in an in-memory member queue for a free team member of its role. The task keeps its slot and reservation while it waits. See [Role steps and member queues](CONFIGURATION.md#role-steps-and-member-queues).

Dispatch:

- The dispatcher claims the oldest eligible task across the ready and queued states.
- It skips projects at capacity. For queued work it also skips projects that an unreconciled interrupted task holds. It excludes any task whose earlier worker is still tearing down.
- Approval expiry, quota renewal and terminal workspace sweeps run on ticks while workers are active.

On an orderly shutdown, the dispatcher cancels and joins all workers. Each running task becomes `ready` at the same step, with its workspace kept. A task with a requested cancellation is cancelled instead. See [Recovery and trust](#recovery-and-trust).

## Admission and execution

Admission pins the active immutable revision and assigns a FIFO sequence. The hub caches a bounded set of parsed workflow catalogs by revision ID. Retrying the same normalized request with the same local idempotency key returns the original task. Reusing the key with different inputs returns a conflict.

### Workspaces

Each task works in its own Git repository, checked out detached at the commit the task starts from. [Security](SECURITY.md#task-workspaces) says what this isolates and what it does not.

- The repository lives in the workspace directory. It reads the objects of the project in place through Git alternates, so creating it copies only the files of the checkout.
- It has no remote and no hook. It has a copy of the branch it starts from and of the tags in that history, and no other ref. Of the project settings it keeps only the identity and the line endings.
- While the workspace exists, a ref under `refs/goworker/` in the project keeps the starting commit from being pruned. The Git processes that change these refs or create a workspace hold a lock on the Git directory of the project. After a daemon is killed, the next one waits for the Git that still runs. A file system without `flock` has no such wait.
- The daemon never opens the repository of a workspace once it exists. Evidence and delivery read the workspace files through the project's own repository with a temporary index. Nothing an agent does with Git in its workspace changes them.
- Git runs with an argument vector and the allowlisted environment, so filters never see daemon secrets. It runs no hooks.
- Agent adapters start commands the same way. Each command runs in its own process group with bounded output, a deadline and signal escalation.
- The daemon keeps bounded logs and diff evidence under its state directory. Diff evidence is capped at 4 MiB. Large binary files count only by their hash. A larger diff of text fails the task.
- The agent CLI gets instructions, inputs and evidence in its prompt.

### Concurrency

- The hub serializes workspace creation, delivery and removal, including recovery changes.
- Deliveries into a branch run one at a time per repository. A delivery holds the Git lock only while it merges and moves the branch. It does not hold it while the project check runs.
- Agent execution and task-local evidence capture can run concurrently.
- A completing attempt cleans up its workspace. A periodic sweep retries the removal for terminal tasks whose workers have exited.

### Approval gates

An approval gate reviews evidence from earlier steps.

- The stored subject binds the current workspace snapshot and the task policy. Approval requires the full subject hash.
- The hub checks the workspace before it takes the policy lock for the active-policy check and the decision.
- Execution restores step evidence and approval state from the audit events. Before it continues approved work, it checks the workspace and the active policy again.
- A stale hash or a changed workspace returns a conflict on approval.

### Actions

An action step is its own gate. It does not review earlier steps; it proposes one action.

- The subject binds the exact data and the target that a person saw, besides the workspace and the policy.
- An approved action keeps the task at its step, and the next attempt carries it out once. It checks the target again first and asks again when it changed.
- A failure or a doubt opens a new approval at the same step. Earlier actions are never repeated.
- A built-in action plans before it acts, so it finds what is already done. A tool cannot, so a person says what happened.

### Requested changes

A reviewer can request changes with feedback instead.

- The approval ends as `changes_requested`. The task becomes `ready` at the step named by `revise`, or at the last agent step before the gate.
- The step runs again with a "Reviewer feedback" data section added to its prompt. Then the checks and the fix loop run as usual. A new approval opens for the new evidence, which lists only the attempts of the revision.
- The gate allows `max_revisions` requests. A request beyond that is a conflict and leaves the approval pending.
- The feedback lives with the approval row, so a restart in between keeps it.
- A change to the authority of the gate step can supersede an unconsumed decision. The hub also checks the authority of each step against the active revision before the step runs.
- Before the gate, an agent step with `rework` can send the work back by itself. When its handoff verdict asks for changes, the cursor moves back to the named step in the same transaction that records the verdict. This repeats up to the round budget of the step.

See the [socket API](API.md) and [configuration](CONFIGURATION.md#review-rounds).

## Usage limits

When an agent reports that the provider usage limit is reached, the attempt ends and the task becomes `paused`. The reason is `provider_limit` or `retry_window`, and the task gets a `resume_at` time. The task uses the provider's own time when it gives one. Otherwise it waits 15 minutes.

- The task keeps its workspace and the provider session ID. It releases the slot, and the next queued task runs.
- On each tick the dispatcher moves due quota-paused tasks to ready. They keep their original FIFO position and project reservation.
- It also moves a paused task to ready before its time when another member of the role can take the step over. See [When a member runs out of quota](CONFIGURATION.md#when-a-member-runs-out-of-quota).
- The retried attempt restarts the interrupted step on the changes already in the workspace, and tells an agent that can edit that they are there. It passes the stored session ID to an agent that keeps its conversations.
- The resume time is stored and compared with the clock every second, so a pause outlives a restart, a sleep or a power cut.
- Cancel works on a paused task.

A spent daily budget pauses a task with the reason `budget` until the next day. A provider that needs a login pauses it with `login_required`. It waits until you log in and run `goworker resume`.

The executor checks the authority of each step against the active revision before the step runs. A published revision can change the authority of a step a task is about to run. The task then does not fail. It pauses with the reason `config_changed` and keeps its workspace and completed steps. The quota timer never resumes it. `goworker repin TASK` moves it to the active revision and queues it at the same step. See [Repin](API.md#repin).

The daemon records what each attempt consumes. See [Usage](API.md#usage).

## Recovery and trust

A task that runs when the daemon stops goes on by itself when a daemon starts.

- After an orderly stop, the task is ready at the same step. The daemon ended its processes.
- After a crash or a power cut, the next daemon first ends the process groups that the old one had recorded. Then, in one transaction, it readies the orphaned running attempts and cancels the cancelling ones. It does this before it serves requests.
- The step runs again in the retained workspace. A task whose workspace is gone fails, because the work of its earlier steps went with it.
- An agent that can edit is told that its previous run was cut.
- An approval given before a cut agent step no longer holds, because that step may have changed the approved work.
- A step cut by three crashes in a row, with no step completed in between, runs once more. A fourth crash interrupts the task and holds its project. So a step that kills the daemon does not repeat forever.

Some cases stop work instead:

- When a process of the old daemon cannot be ended, or its record cannot be read, the hub interrupts the orphaned attempts and pauses dispatch.
- A process whose termination cannot be verified interrupts its task and pauses dispatch, because it may affect any project.
- A failed delivery interrupts only that task. It holds only its project: no queued task of that project starts until the task is reconciled. Other projects go on.
- A failure to save the partial work of a failed task interrupts only that task and holds no project. Its workspace has the only copy of the work, so it stays, and the task stays in the inbox, until the task is reconciled.
- Every other unreconciled interrupted task holds its project. A hold survives a restart and a resume.
- Pending approvals, quota pauses and queued tasks stay durable.

The daemon does not retry an `interrupted` task by itself. An interrupted workspace can stay in place for investigation. The operator reconciles processes and workspaces with `goworker recover` before `goworker resume`.

Trust:

- The control socket has mode `0600`, and the daemon refuses a state directory that other users can open.
- Every operator request, reads included, needs a credential: the operator token in `STATE_DIR/operator.token`, or a scoped token that the route accepts. Agents are not given the operator token.
- The runtime trusts the local operator. A process of the same OS user that can read the state directory can read the operator token. See [Security](SECURITY.md).
- The audit records task transitions and gate decisions. Each event names the credential behind it: operator, scoped token, agent, or the daemon's own rules. That is not an independently authenticated identity.
- The daemon sends no notifications. The window shows system notifications; see the [desktop guide](../desktop/README.md#notifications).

Continuation runs inside the agent step executor.

- After a successful invocation of a profile with `max_continues`, a valid `{"status":"incomplete"}` handoff starts another invocation. It uses a fixed prompt, the session that the invocation reported and the same workspace. It has its own numbered log.
- Before it launches, the executor checks cancellation and authority again. Then the store commits the `step_continued` event and the usage of the prior invocation.
- Only a `done` handoff captures evidence for checks, approvals and delivery.
- Exit failures, protocol errors, timeouts, output caps, turn limits and malformed handoffs follow their ordinary paths.
- A named revision can resume the conversation of a completed step for the original member and profile. A quota restart of such a step starts a new conversation.

See [State](STATE.md) for the budget and checkpoint lifecycle.

A provider session belongs to one task and to the profile that produced it. Sessions never carry across tasks.
