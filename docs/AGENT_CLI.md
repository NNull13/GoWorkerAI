# Agent CLI

`goworker agent` lets an agent step interact with the hub through a single command limited to the active profile's grants.

## Environment and token

For every agent step, the daemon:

- Creates a random per-attempt bearer token, keeps only its SHA-256 hash in memory, and writes the raw token to `agent.token` (mode `0600`) inside the task's artifacts directory.
- Passes `GOWORKER_SOCKET` (Unix socket path) and `GOWORKER_AGENT_TOKEN_FILE` (path to `agent.token`) to the agent process. The token itself is never placed in `argv` or environment variables.
- Prepends the directory of the running `goworker` binary to the child's `PATH` and adds a short preamble naming `goworker agent help` to the prompt instructions section.
- Binds the token to the current profile only while an agent invocation runs. Checks and approval gates have no active agent profile.
- Cancels and drains broker calls and agent task operations when the invocation ends, before another profile starts. Each attempt has its own broker, pinned to the task revision.
- Revokes the token hash, deletes `agent.token`, and closes the attempt's broker during teardown.

Missing `GOWORKER_SOCKET` or `GOWORKER_AGENT_TOKEN_FILE` exits with code 2.

## Subcommands

```text
goworker agent help
goworker agent tools [query]
goworker agent describe <tool>
goworker agent call <tool> --json <json|->
goworker agent task submit --workflow W --inputs <json|-> [--base TASK]
goworker agent task status <id>
goworker agent note <text|->
goworker agent mcp
goworker agent skill   # prints "not available yet" and exits 0
goworker agent team
```

- `help` prints a compact summary of the member profile, granted broker-callable tools, and available commands (at most 20 lines).
- `tools` and `describe` show broker-callable tools granted to the caller's profile. The provider CLI handles direct MCP discovery.
- `call` runs through the tool broker under the caller's task and profile grants. Denied calls exit 6 and are audited as `broker_call` with result `denied`.
- `task submit` queues a child task in the same project with `source: agent/<task_id>`. It works only for a profile that holds the `task.submit` grant, and only for a workflow listed in that definition's `workflows` (see [Configuration](CONFIGURATION.md#launching-tasks-from-an-agent)). Other submissions fail with `403 TOOL_DENIED` and exit 6. The reply includes `parent_id` (the calling task). Repeating an identical submission returns the existing child with `deduplicated: true` instead of queuing another. A parent can launch at most `max_children` tasks (default 3); a new child beyond that fails with `409 CONFLICT`. `--base TASK` (`base_task` in JSON) starts the child from the delivered work of a succeeded task of the same mission, that is, one that descends from the same first task ([Building on another task](CONFIGURATION.md#building-on-another-task)). `call task.submit --json '{"workflow": W, "inputs": {...}}'` goes through the same rules and is audited as `broker_call`.
- `task status` returns status for the agent's own task or the children it launched only (404 otherwise).
- `note` appends an `agent_note` event (max 4 KiB) to the agent's task.
- `mcp` serves newline-delimited JSON-RPC 2.0 MCP over stdio (`initialize`, `tools/list`, `tools/call`) backed by `/agent/v1/`. `tools/list` uses the same catalog and omits `direct` MCP servers.
- `team` returns the team roster containing only `{name, role, description}` for each member.

## Adapter integration

- **Codex:** when agent env vars are present, configures `mcp_servers.goworker` running `goworker agent mcp` with the two path variables.
- **Claude:** when agent env vars are present, adds `Bash` to `--tools`, appends `Bash(goworker agent:*)` to `--allowedTools`, removes `Bash` from `--disallowedTools`, and keeps `--permission-mode dontAsk` so no other Bash command is allowed on `read_only` or `edit` profiles.

## Isolation

Agent bearer tokens are rejected with `403 FORBIDDEN_AGENT` on every operator route. Operator routes that change state also require the operator token, which agents never receive: their environment carries only `GOWORKER_SOCKET` and `GOWORKER_AGENT_TOKEN_FILE`, never `GOWORKER_STATE_DIR` or `GOWORKER_OPERATOR_TOKEN_FILE`. Agents cannot decide approvals, publish configuration, cancel tasks, or resume the hub through the socket. An agent that can read the state directory can still read the operator token; see [Security](SECURITY.md).
