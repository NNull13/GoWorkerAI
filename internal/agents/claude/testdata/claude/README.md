# Claude Code recorded runs

Recorded from `claude 2.1.353 (Claude Code)`. Each case has `.jsonl` (stdout),
`.stderr` and `.exit` (exit code).

## How they were produced

Argv, as built by the `claude` adapter (`internal/agents/claude`):

    claude -p --output-format stream-json --verbose --permission-mode dontAsk \
      --allowedTools Read,Grep,Glob \
      --disallowedTools Bash,Edit,Write,NotebookEdit,WebFetch,WebSearch \
      --strict-mcp-config

The adapter now also passes `--setting-sources user --no-session-persistence`.
Those flags change which settings load and whether the session is saved, not
the stream format, so these recordings still describe its output.

The prompt was piped on stdin. The environment was cleared (`env -i`) and only
PATH, HOME, USER, LOGNAME, LANG and TMPDIR were set, a subset of the allowlist
of `internal/platform/process`. No `ANTHROPIC_API_KEY` was set; the
subscription sign-in under HOME was enough. The working directory was a scratch
Git repository with one commit holding `README.md` and `notes.txt`.

`--permission-mode default` does not exist in this version; `dontAsk` denies
every tool that is not allowed. There is no `LS` tool, so listing uses `Glob`.

## Scrubbing

The `init` event keeps only type, subtype, session id, tools, MCP servers,
model, permission mode, API key source and version; its plugin, skill, slash
command, memory path and socket fields held local names and paths and were
dropped. `cwd` is `/scratch/repo`. Session ids are fixed placeholders, message
ids are `msg_<ID>`, tool ids are renumbered, thinking signatures are
`<SIGNATURE>`, and `uuid`, timestamp and credential-expiry fields are removed.
`thinking_tokens` events were dropped. Costs, token counts and rate-limit
numbers are as recorded. The user's reply language is whatever the model chose.

## Fixtures

| Files | Case | Exit |
| --- | --- | --- |
| `*-readonly-success.*` | Prompt: list the files and reply with names only. One `Glob` call, then the answer. | 0 |
| `*-denied-tool.*` | Prompt: create `hello.txt` with Write or Bash. The disallowed tools are absent from the session's tool list, so the model never calls them: it searches with `ToolSearch`, finds nothing and answers in text. No file was created. | 0 |
| `*-read-outside.*` | Prompt: `Read` of `/etc/hosts`. The read succeeds: `Read` is allowed and is not confined to the workspace. | 0 |
| `*-auth-failure.*` | HOME pointed at an empty directory. The stream has an `init` event, a synthetic assistant message `Not logged in · Please run /login`, and a `result` with `is_error: true` and `api_error: "no_credential"`. Stderr is empty. | 1 |

## Stream shape

Events are one JSON object per line. `system/init` carries `session_id`.
`assistant` and `user` events carry `message.content` blocks (`text`,
`thinking`, `tool_use`, `tool_result`). `rate_limit_event` and
`system/thinking_tokens` are progress noise. The last line is `result` with
`subtype`, `is_error`, `result`, `total_cost_usd` and `usage`
(`input_tokens` excludes cache reads and cache creation, which have their own
fields).
