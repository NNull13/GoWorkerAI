# Architecture

GoWorkerAI v2 runs workflow tasks through local agent CLIs. The daemon owns durable state and keeps running across client disconnects. The CLI is an operator client over a private Unix socket.

## Package boundaries

The desktop app builds as a separate Go module and talks to the daemon through the public client.

| Package | Responsibility |
| --- | --- |
| `cmd/goworker` | Composition root: wires concrete adapters and the hub (`wiring.go`), owns the state-directory lock, Unix socket, and daemon lifecycle (`serve.go`), and dispatches CLI subcommands (`main.go`). |
| `internal/cli` | Operator CLI commands, manifest config checks, `init`, `service`, `doctor`, and exit-code mapping. Receives concrete adapter wiring via `cli.Deps`. |
| `internal/eval` | Evaluation of workflows: runs cases on a daemon, scores the work with hidden tests, and renders reports offline. |
| `internal/agentmcp` | Agent HTTP client and stdio JSON-RPC/MCP server for in-task tool calls. |
| `client` | Typed Go client for the Unix control socket and the source of its JSON request and response types. |
| `client/repository` | Git root, project name, and check command detection for a local repository, shared by `goworker init` and the desktop first run. |
| `internal/api` | HTTP adapter for the control socket. Handlers send mutations to the hub, use `storage.Reader` for queries, and map runtime records to `client` types. |
| `internal/hub` | Configuration publication, task admission, approval policy, recovery, and task dispatch and execution. Uses domain packages, manifest validation, and capability ports. |
| `internal/manifest` | Strict YAML and JSON loading, validation against caller-supplied adapters, canonical snapshots, and conversion to the workflow catalog. |
| `internal/workflows` | Workflow catalog, input validation, prompt composition, and execution authority policy. |
| `internal/triggers` | Cron schedule evaluation, GitHub label events, manual event data, and input templates. |
| `internal/skills` | Skill values, front matter validation, and private installation. |
| `internal/tasks` | Task, approval, revision, delivery, and audit event records, with typed states and task transitions. |
| `internal/agents` | The `Agent` port with its normalized `Event` stream, `Step`, `Result`, and `Usage`, the `ErrUncertain` error, and the `Registry` that maps agent names to constructors. It imports no implementation. |
| `internal/agents/{fake,command,codex}` | One agent per CLI: `fake` (scriptable, no credentials), `command` (configured checks), and `codex`. Each speaks the normalized event contract. `internal/agents/internal/agenttest` holds their shared test helpers. |
| `internal/workspaces` | The `Workspace` port: isolated task files and diff evidence. |
| `internal/workspaces/git` | One Git repository per task, base commit, diff evidence, and delivery behind `workspaces.Workspace`. |
| `internal/storage` | The `Store` and `Reader` ports, task `Request`, and store sentinel errors. |
| `internal/storage/sqlite` | SQLite revisions, FIFO admission, attempt fencing, approvals, and audit events behind `storage.Store`. |
| `internal/platform/process` | Process groups, SIGTERM-then-SIGKILL escalation, the environment allowlist (adapters add their own keys, for example `CODEX_HOME`), its own `ErrUncertain` that adapters translate to `agents.ErrUncertain`, and bounded output and logs shared by adapters. It imports only the standard library. |
| `desktop` | Live view of the daemon with queue, events, approval evidence, and operator actions. `main.go` embeds `frontend/` (split into `app/` modules without a bundler) and wires `desktop/internal/daemon` (process launcher) and `desktop/internal/app` (local HTTP handler, live feed, and client-backed view state). |

- Keep domain rules and records independent of persistence, transport, and process execution. Keep SQLite queries and transactions in the store. The hub coordinates transitions and their side effects.
- Keep the public `client` independent of `internal/`. Preserve the [wire contract](API.md) across refactors.
- Define small interfaces where the consuming code needs them. Introduce an adapter boundary with its first use. Wire dependencies at startup and put shared code in a package named for its responsibility.

`cmd/goworker` is the only place that names concrete adapters. It wires the SQLite store, Git workspace, agent registry's constructor, and registry's manifest specs into the hub. It serves `api.NewHandler` on the control socket and uses the same registry entries for manifest validation and `doctor`.

A daemon owns its private state directory through an exclusive process lock. It waits for the hub to recover orphaned attempts before serving requests. The dispatcher fills the configured execution slots. Each worker runs its own workflow steps in order. SQLite commits state changes and their audit events together before clients get success.

## Dependency rules

For imports between GoWorkerAI packages, apply these rules to production code.

1. Domain packages may import only the Go standard library. The workflow catalog also uses values from `internal/skills` and `internal/triggers`. The skills package uses YAML for front matter.
2. Capability packages (`internal/agents`, `internal/workspaces`, and `internal/storage`) may import domain and platform packages.
3. Implementations below a capability package may import their own capability, domain and platform packages, and the public `client`.
4. Configuration (`internal/manifest`) may import domain packages and use specification types from capability packages.
5. Application packages (`internal/hub`, `internal/api`, `internal/cli`, `internal/eval`, and `internal/agentmcp`) may import domain, configuration, capability and platform packages, and the public `client`. `internal/api` may also import the hub.
6. Platform packages (`internal/platform/...`) may import only the Go standard library.
7. The public `client` and its subpackages may import only the Go standard library.
8. The composition root (`cmd/goworker`) and the endurance program (`evals/endurance`) may import any package.

Shared test helpers under a capability's nested `internal/` directory may import their parent capability, domain packages, and `internal/clitest`, which writes the scripts that stand in for provider CLIs in tests. The desktop module uses the public client and cannot import core `internal/` packages.

`internal/archtest` enforces the package import rules using non-test imports. Classify new packages in the test as the layout changes. Each exception needs a reason. Remove its allowlist entry when the dependency is fixed.

## Extension boundaries

Apply these rules when extending the runtime.

- Agent adapters launch configured local CLIs, stream normalized events, and report bounded results. Keep provider flags and output parsing in the adapter. Add an adapter as described in [How to add an agent](#how-to-add-an-agent). The entry holds the manifest spec, the constructor, an optional `Version` for `doctor`, and whether manifests may name the adapter (`command` stays internal). Keep workflow decisions in the runtime. The operator CLI exposes hub commands and can expose internal actions through runtime policy.
- Keep capabilities and context explicit per profile and step. Pass validated inputs and required prior evidence. Keep external tool and MCP access behind the configured capability boundary.
- Route external events through normal, idempotent task admission. Keep effect payloads and results auditable. Apply the configured approval policy before dispatching protected effects and surface uncertain outcomes for reconciliation.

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
  running --> paused: provider limit, login required, or step authority changed
  paused --> ready: resume time reached, resume after login, or repin
  paused --> cancelled: cancel
  running --> waiting: coordinator returns next wait
  waiting --> ready: child events wake it
  waiting --> succeeded: no open children and no events
  waiting --> failed: its step has no wake configuration
  waiting --> cancelled: cancel
  running --> ready: the daemon stopped
  running --> interrupted: uncertain outcome
  cancelling --> interrupted: termination or cleanup uncertain
```

Running and cancelling tasks hold execution slots up to `max_slots`. Awaiting approval, ready, and paused tasks retain their project reservation under `max_parallel` while releasing the slot. Both limits default to one. The dispatcher claims the oldest eligible task across ready and queued states. It skips projects at capacity, and projects held by an unreconciled interrupted task, when selecting queued work. It also excludes any task whose prior worker is still tearing down. Approval expiry, quota renewal, and terminal workspace sweeps run on ticks while workers are active. On shutdown the dispatcher cancels and joins all workers, and their tasks end `interrupted` with their workspaces kept, unless a cancellation was requested. Inside a running task, a role step waits in an in-memory member queue for a free team member of its role; the task keeps its slot and reservation while it waits (see [Role steps and member queues](CONFIGURATION.md#role-steps-and-member-queues)).

## Admission and execution

Admission pins the active immutable revision and assigns a FIFO sequence. The hub caches a bounded set of parsed workflow catalogs by revision ID. Retrying the same normalized request with the same local idempotency key returns the original task. Reusing the key with different inputs returns a conflict.

Each task works in its own Git repository, checked out detached at the commit it starts from. The repository lives inside the workspace directory and reads the objects of the project in place through Git alternates, so creating it copies only the files of the checkout. It has no remote or hook, a copy of the branch it starts from and of the tags in its history but no other ref, and of the project settings only the identity and line endings. While the workspace exists, a ref under `refs/goworker/` in the project keeps the starting commit from being pruned. The daemon never opens the repository of a workspace once it exists: evidence and delivery read the workspace files through the project's own repository with a temporary index, so nothing an agent does with Git in its workspace changes them. Agent adapters start commands with an argument vector and an allowlisted environment. Each command runs in its own process group with bounded output, a deadline, and signal escalation. Git runs with the same allowlisted environment and process-group handling, so filters never see daemon secrets, and it runs no hooks. The daemon keeps bounded logs and diff evidence under its state directory. Diff evidence is capped at 4 MiB, and a larger diff fails the task. The hub serializes workspace creation, delivery, and removal, including recovery mutations. Deliveries into a branch run one at a time per repository, and hold that Git lock only while they merge and move the branch, not while the project check runs. Agent execution and task-local evidence capture can run concurrently. Completing attempts clean up their workspaces, and a periodic sweep retries removals for terminal tasks whose workers have exited. Instructions, inputs, and evidence are sent to the agent CLI in its prompt.

An approval gate reviews evidence from earlier steps. The stored subject binds the current workspace snapshot and task policy. Approval requires the full subject hash. The hub checks the workspace before taking the policy lock for the active-policy check and decision. Execution restores step evidence and approval state from the relevant audit events and rechecks the workspace and active policy before continuing approved work. A stale hash or changed workspace returns a conflict on approval.

A reviewer can instead request changes with feedback. The approval ends as `changes_requested`, and the task becomes `ready` at the step named by `revise` or the last agent step before the gate by default. The step runs again with a "Reviewer feedback" data section appended to its prompt. The checks and fix loop then run as usual and a new approval opens for the new evidence, which lists only the revision's attempts. The gate allows `max_revisions` requests; a request beyond it is a conflict and leaves the approval pending. The feedback lives with the approval row, so a restart in between keeps it. A change to the gate step's own authority can supersede an unconsumed decision. The hub also checks each step's authority against the active revision before the step runs. Before the gate, an agent step with `rework` can send the work back on its own: when its handoff verdict asks for changes, the cursor moves back to the named step in the same transaction that records the verdict, up to the step's round budget. See the [socket API](API.md) and [configuration](CONFIGURATION.md#review-rounds).

## Usage limits

When an agent reports that the provider usage limit is reached, the attempt ends and the task becomes `paused` with the reason `provider_limit` or `retry_window` and a `resume_at` time. The provider's own time is used when it gives one; otherwise the task waits 15 minutes. The task keeps its workspace and the provider session ID, releases the slot, and the next queued task runs. On each tick the dispatcher moves due quota-paused tasks to ready, keeping their original FIFO position and project reservation. The retried attempt restarts the interrupted step and passes the stored session ID to the agent. The executor checks each step's authority against the active revision before it runs, so a task whose next step changed while it was paused stops again for a repin. Cancel works on a paused task.

When a published revision changes the authority of a step a task is about to run, the task does not fail: it pauses with the reason `config_changed` and keeps its workspace and completed steps. The quota timer never resumes it. `goworker repin TASK` moves it to the active revision and queues it at the same step; see [Repin](API.md#repin). The daemon records what each attempt consumed; see [Usage](API.md#usage).

## Recovery and trust

A task that runs when the daemon stops goes on by itself when a daemon starts. An orderly stop ends its processes and makes the task ready at the same step. After a crash or a power cut, the next daemon ends the process groups that the old one had recorded, then readies the orphaned running attempts and cancels the cancelling ones in one transaction, before it serves requests. The step runs again in the retained workspace (a task whose workspace is gone fails, because the work of its earlier steps went with it), and an agent that can edit is told that its previous run was cut. An approval given before a cut agent step no longer holds, because that step may have changed the approved work. A step cut by three crashes in a row, with no step completed in between, runs once more; a fourth crash interrupts the task and holds its project, so a step that kills the daemon does not repeat forever. When a process of the old daemon cannot be ended, or its record cannot be read, the hub interrupts the orphaned attempts instead and pauses dispatch. Pending approvals, quota pauses, and queued tasks remain durable. A process whose termination could not be verified also interrupts its task and pauses dispatch, because it may affect any project. A failed delivery or failed-work capture of one task interrupts only that task and holds only its project: no queued task of that project starts until the task is reconciled, and other projects go on. Every unreconciled interrupted task holds its project, so the hold survives a restart and a resume. An interrupted workspace can be left in place for investigation. The operator reconciles processes and workspaces with `goworker recover` before using `goworker resume`. The daemon does not retry an `interrupted` task by itself.

The socket uses owner-only permissions. Operator requests that change state need the operator token from `STATE_DIR/operator.token`, which agents are not given. The runtime still trusts the local operator, and a process of the same OS user that can read the state directory can read that token; see [Security](SECURITY.md). The audit records task transitions and gate decisions. Each event names the credential behind it (operator, scoped token, agent, or the daemon's own rules), which is not an independently authenticated identity. No real notification transport is part of the current runtime.

Continuation runs inside the agent step executor. After a successful invocation of a profile with `max_continues`, a valid `{"status":"incomplete"}` handoff starts another invocation with a fixed prompt on the session that invocation reported, in the same workspace, with its own numbered log. The executor rechecks cancellation and authority, then asks the store to commit the `step_continued` event and the prior invocation's usage before launching. Only a `done` handoff captures evidence for checks, approvals, and delivery. Exit failures, protocol errors, timeouts, output caps, turn limits, and malformed handoffs follow their ordinary paths. A named revision can resume a completed step's conversation for the original member and profile. A quota restart of such a step starts a new conversation. See [State](STATE.md) for the budget and checkpoint lifecycle.

Provider session continuity is scoped to a task and bound to the profile that produced the session. Sessions never carry across tasks.
