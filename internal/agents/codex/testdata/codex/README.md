# Codex CLI recorded runs

Recorded from `codex-cli 0.174.0-alpha.17` (the Codex bundled with the ChatGPT
desktop app; the Homebrew `codex` fails with `spawn ... ENOENT`). Each case has
`.jsonl` (stdout), `.stderr` and `.exit` (exit code).

## How they were produced

Argv, as built by the `codex` adapter (`internal/agents/codex`):

    codex -a never exec --json --sandbox {read-only|workspace-write} -

The prompt was piped on stdin. The environment was cleared (`env -i`) and only
PATH, HOME, USER, LOGNAME, LANG and TMPDIR were set, matching the environment
allowlist of `internal/platform/process`; these six are a subset of that
allowlist. The working directory was a scratch Git repository holding a Go
module with a failing test (`Add` returns `a - b`). Secrets, request and ray
ids, timestamps, quota reset times (`<RESET_TIME>`) and home paths were scrubbed.

## Fixtures

| Files | Case | Exit |
| --- | --- | --- |
| `*-edit-usage-limit.*` | Edit task, `workspace-write`. Auth succeeded, then the account usage limit was hit. | 1 |
| `*-readonly-usage-limit.*` | Read-only task, `read-only`. Same usage-limit failure. | 1 |
| `*-cancel-sigterm.*` | `workspace-write` run sent SIGTERM after 2 s. Only `thread.started` and `turn.started` were emitted. | 143 |
| `*-auth-failure.*` | `read-only`, HOME pointed at an empty directory with no credentials. Codex retries and ends with 401. | 1 |
| `*-edit-success.*` | Edit task, `workspace-write`, in a scratch repository with one commit: create `hello.txt`. Codex edits through a shell command, so there is a `command_execution` item and no `file_change` item. | 0 |
| `*-readonly-success.*` | Read-only task, `read-only`: list the files. Two `command_execution` items. | 0 |

## Success runs

The success runs were recorded later with the same argv and environment, in a
scratch repository holding one `README.md` commit. The user name in `ls -l`
output was replaced with `user`. They show the success path: `thread.started`
(`thread_id`), `turn.started`, `item.started` and `item.completed` for
`agent_message` and `command_execution` items, and `turn.completed` with
`usage` (`input_tokens`, `cached_input_tokens`, `cache_write_input_tokens`,
`output_tokens`, `reasoning_output_tokens`). There is no cost field. Stderr
carries a warning that the thread asks a human for approval, even with
`-a never`.
