# Agent CLI

`goworker agent` lets an agent step use the hub through one command. It can use only what its profile is granted.

## Environment and token

For every agent step, the daemon:

- Creates a random bearer token for the attempt. It keeps only the SHA-256 hash of the token in memory.
- Writes the token to `agent.token` (mode `0600`) in the task's artifacts directory.
- Passes `GOWORKER_SOCKET` (the Unix socket path) and `GOWORKER_AGENT_TOKEN_FILE` (the path of `agent.token`) to the agent process. The token is never in `argv` or in an environment variable.
- Puts the directory of the running `goworker` binary first in the child's `PATH`.
- Adds a short note about `goworker agent help` to the instructions part of the prompt.

Each attempt has its own broker, pinned to the task revision. The token works only while an agent invocation runs. Checks and approval gates have no agent profile, so the daemon refuses the token there. When an invocation ends, the daemon cancels its broker calls and task operations and waits for them before it starts another profile.

During teardown, the daemon revokes the token hash, deletes `agent.token` and closes the broker.

The command exits with code 2 when `GOWORKER_SOCKET` or `GOWORKER_AGENT_TOKEN_FILE` is missing. It also exits with 2 when the token file cannot be read or is empty.

## Subcommands

```text
goworker agent help
goworker agent tools [query]
goworker agent describe <tool>
goworker agent call <tool> --json <json|->
goworker agent task submit --workflow W --inputs <json|-> [--project P] [--base TASK] [--acceptance TEXT]
goworker agent task status <id>
goworker agent note <text|->
goworker agent mcp
goworker agent skill   # prints "not available yet" and exits 0, even without the variables
goworker agent team
```

A `-` argument reads standard input. JSON input is limited to 64 KiB.

- `help` prints the member profile, the granted tools that the broker can call, and the commands.
- `tools` and `describe` show the broker-callable tools granted to the caller's profile. The provider CLI finds `direct` MCP servers itself.
- `call` runs a tool through the broker under the grants of the caller's task and profile. A tool that is not granted, or that has an effect, is denied. A denied call exits 6 and is audited as `broker_call` with the result `denied`.
- `task submit` queues a child task, in the same project unless `--project` names another one, with `source: agent/<task_id>`. The reply includes `parent_id`, the calling task. `waits_for: start_approval`, here and in `task status`, says that a person still has to [approve its start](CONFIGURATION.md#start-approval).
- `task status` shows the agent's own task or a child it launched. Any other task gives 404.
- `note` appends an `agent_note` event to the agent's task. A note is at most 4 KiB and cannot be empty.
- `mcp` serves JSON-RPC 2.0 MCP over stdio, one message per line. It answers `initialize`, `tools/list` and `tools/call`, and uses `/agent/v1/`. `tools/list` shows the same tools as `tools`, without `direct` MCP servers.
- `team` returns the team roster. Each member has only `name`, `role` and `description`.

### Submit rules

- The profile must hold the `task.submit` grant. The workflow must be in the `workflows` list of that tool definition. See [Configuration](CONFIGURATION.md#launching-tasks-from-an-agent). Any other submission fails with `403 TOOL_DENIED` and exit 6.
- Repeating an identical submission returns the existing child with `deduplicated: true`. It does not queue another.
- A parent can launch at most `max_children` tasks, 3 by default. The `budgets.children_per_objective` rail can lower the limit. A new child beyond it fails with `409 CONFLICT`.
- `--project P` (`project` in JSON) runs the child in another project of the team. The `projects` list of the tool definition must have it, else the submission fails with `403 TOOL_DENIED`.
- `--base TASK` (`base_task` in JSON) starts the child from the delivered work of a succeeded task of the same mission. That is a task that descends from the same first task, in the same project as the child. See [Building on another task](CONFIGURATION.md#building-on-another-task).
- `--acceptance TEXT` (`acceptance` in JSON) gives the child its [acceptance criteria](CONFIGURATION.md#acceptance-criteria).
- `call task.submit --json '{"workflow": W, "inputs": {...}}'` follows the same rules and is audited as `broker_call`.

## Adapter integration

Only the `codex` and `claude` adapters add settings for the agent command. Other adapters get the environment and the `PATH` only. The adapters act when the two variables are present.

- **Codex:** configures `mcp_servers.goworker` to run `goworker agent mcp` with the two variables.
- **Claude:** adds `Bash` to `--tools`, appends `Bash(goworker agent:*)` to `--allowedTools` and removes `Bash` from `--disallowedTools`. It keeps `--permission-mode dontAsk`. On `read_only` and `edit` profiles, no other Bash command is allowed. On `edit_and_run` it adds `goworker agent mcp` as the MCP server `goworker` instead, because the command sandbox of Claude Code blocks the socket of the daemon.

## Isolation

An agent token works only on the `/agent/v1/` routes. Every operator route refuses it with `403 FORBIDDEN_AGENT`, reads included. So the agent token cannot decide approvals, publish configuration, cancel tasks or resume the hub.

The agent's environment holds no `GOWORKER_STATE_DIR` and no `GOWORKER_OPERATOR_TOKEN_FILE`. It does not hold the operator token.

This is not a boundary between processes of the same OS user. An agent that can read the state directory can read `operator.token` and act as the operator. Whether it can depends on its provider's limits. See [Security](SECURITY.md#residual-risk).
