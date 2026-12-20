# Codex CLI recorded runs

Recorded from `codex-cli 0.174.0-alpha.17` (the Codex bundled with the ChatGPT
desktop app; the Homebrew `codex` fails with `spawn ... ENOENT`). Each case has
`.jsonl` (stdout), `.stderr` and `.exit` (exit code).

## How they were produced

Argv, as built by the `codex` adapter (`internal/adapters/agents/codex`):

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

## Gaps

The ChatGPT account used for the spike was out of quota, so no run reached a
model response. These fixtures contain no `item.*` events with real work
(command execution, file changes, agent messages), no `turn.completed`, and no
usage block. Re-record the edit and read-only cases when quota is available.
