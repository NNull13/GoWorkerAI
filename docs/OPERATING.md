# Operating GoWorkerAI

This page takes a task from submission to delivery with the `goworker` CLI. It assumes nothing else. `goworker help --agent` prints a condensed copy, and the operator MCP server (`goworker mcp`) sends the same text as its `initialize` instructions.

## The daemon

One daemon per state directory owns the queue, the workspaces, and a SQLite log. Every other command is a client of it.

- **State directory.** `--state-dir DIR` (before the command), else `GOWORKER_STATE_DIR`, else `goworker` in your user config directory. Use a short absolute path: it holds the socket `hub.sock`.
- **Start.** `goworker serve` runs in the foreground and holds an exclusive lock on the directory. `goworker service install` runs it as a user service. Without a running daemon, commands exit 5.
- **Stop.** `goworker stop` stops the daemon and returns when it has gone. If tasks are running it changes nothing, lists them and exits 4; `goworker stop --force` interrupts them, and `goworker recover` continues them. Under the service, the daemon starts again at the next login until you run `goworker service uninstall`.
- **Operator token.** At every start the daemon writes a new token to `operator.token` in the state directory (mode 0600). The CLI and `goworker mcp` read it on each request, so you never copy it. A missing or stale token exits 6. Never put the token in a prompt, a log, or an agent's environment.
- **Token for an external agent.** `goworker token create NAME` prints the path of a file with a token that cannot decide for you. Start the agent with `GOWORKER_OPERATOR_TOKEN_FILE` set to that path; `goworker whoami` shows what it is. See [Scoped tokens](SECURITY.md#scoped-tokens).

## The loop

1. `goworker config apply goworker.yaml --expect current` publishes the manifest once. `goworker init` writes a first one. See [Configuration](CONFIGURATION.md).
2. `goworker submit WORKFLOW --project ID --input FILE --key KEY` queues a task and prints it. Repeating the same `--key` returns the same task. `--base TASK` starts from the work of a succeeded task ([Building on another task](CONFIGURATION.md#building-on-another-task)).
3. `goworker watch TASK` follows events until the task ends. `goworker status TASK` shows it once. `goworker wait TASK... [--until attention|terminal] [--any|--all] [--timeout DURATION]` blocks until the tasks end (or, with `--until attention`, until one waits for a person) and prints one JSON line per task with `id`, `status`, `reason` and `next_actions`. A pause that ends by itself, like a spent provider limit, is not attention. The MCP tool `task_wait` does the same for up to 10 minutes per call (default 2) and returns `timed_out: true` instead of an error. `goworker logs TASK` lists the logs of its steps (a table on a terminal, JSON otherwise), and `goworker logs TASK --step ID [--round N] [--repair N] [--tail BYTES]` prints the end of one: the latest of the step by default, at most 64 KiB, with a note on stderr when it was cut. Agent logs are the provider's raw JSON lines. The operator MCP tool `task_logs` does the same with a bound of 16 KiB.
4. `goworker inbox` lists what needs you, in order, with the exact commands that resolve each item. `goworker next` prints only the first, or `Nothing needs you.`. Both take `--json`.
5. At an approval, read the evidence with `goworker approvals show TASK` and `goworker diff TASK`, then choose one:
   - `goworker request-changes TASK --feedback "..."` sends the work back to the agent that produced it. A gate allows `max_revisions` requests (default 2); the next one exits 4 and leaves the approval pending.
   - `goworker approve TASK --hash HASH` accepts it. Without `--hash` it asks y/N on a terminal and exits 2 without one. The hash is the full hash or a prefix of at least 12 characters. A stale hash exits 4.
   - `goworker reject TASK --reason "..."` ends the task as `rejected`.
6. A task that succeeds leaves its work on the local branch `goworker/TASK`. `goworker deliver TASK --dry-run` checks that it merges. `goworker deliver TASK [--into BRANCH] [--squash|--merge]` merges it, runs the project check, and deletes the task branch. It never pushes and refuses a checkout with uncommitted changes. Into a protected branch (`main` and `master` by default) it asks you to type the branch name, and without a terminal it needs `--confirm-protected BRANCH`; the project check then always runs. Commits carry no task ID; `goworker list --commit COMMIT` finds the task of one. See [Delivery](CONFIGURATION.md#delivery-into-a-branch).

By default a project has one unfinished task at a time and the daemon runs one task at a time; later tasks wait in the queue. `max_parallel` on the project and `max_slots` raise both.

## Paused tasks

`status` and `inbox` show a paused task's `reason`. The inbox prints the command to run.

| Reason | Meaning | Next command |
| --- | --- | --- |
| `provider_limit`, `retry_window` | The provider's quota is spent. The task queues again at `resume_at`. | Wait, or `goworker resubmit TASK --cancel` for a fresh run. |
| `login_required` | A provider CLI is signed out. | Log in to it, then `goworker resume`. |
| `config_changed` | A published configuration changed the authority of the next step. | `goworker repin TASK` to continue under the active configuration, or `goworker cancel TASK`. |
| `budget` | A daily budget is spent. It resumes the next day. | Wait, or `goworker cancel TASK`. |

Other inbox kinds: `failure` (`failed` or `interrupted`): read `goworker report TASK` and `goworker logs TASK`, then `goworker resubmit TASK` or `goworker handle TASK --note "..."`; for `interrupted` also `goworker recover show TASK`. An interrupted task that is not yet recovered holds its project: its item names the project in `holds` and stays listed even if handled, and its actions are `goworker recover show`, `retry`, `keep` and `discard`, which release the project. `delivery`: a delivery that failed on a conflict or a check: fix it and repeat `goworker deliver TASK`, or dismiss it with `goworker handle`. `autonomy_paused`: `goworker autonomy resume`.

## Brakes

- `goworker pause [--reason TEXT]` stops the daemon from starting new work. Running tasks finish. `goworker resume` lifts it. After an unexpected stop, or when a process could not be stopped for sure, `resume` refuses while that task is `interrupted` and unreconciled: run `goworker recover show TASK`, then `recover discard`, `keep` or `retry`.
- Stopping the daemon, as a reboot, an upgrade or `goworker service uninstall` does, interrupts the running tasks and keeps their workspaces. Queued tasks, approvals and pauses are kept too. Each interrupted task holds its project until you run `goworker recover retry`, `keep` or `discard` on it; to avoid that, run `goworker pause` and wait for the running tasks first. If the daemon is killed, or crashes, its agents and checks go on running until the next start: then the daemon ends them before it does anything else.
- A failed delivery or workspace cleanup of one task holds only its project: other projects keep running, and the project's queued tasks wait until you recover the task. `goworker status` lists held projects in `held` with the commands, and the desktop names them. `resume` does not release a held project; its answer lists the ones still held.
- `goworker autonomy pause` is the kill switch for unattended work: no automatic approvals, coordinator wakes, trigger admissions, automatic deliveries, or child tasks launched by a running coordinator (`task.submit` is refused with `AUTONOMY_PAUSED`) until `goworker autonomy resume`. Your own commands keep working.
- `goworker cancel TASK` cancels one task. `goworker cancel TASK --tree` cancels it and every task it launched, and prints their IDs.

## What needs a person

The code enforces less than the phrase suggests, so read this exactly.

- **The operator MCP server refuses these tools by name**, with an error that says the action is human-only: `approve`, `reject`, `deliver`, `task_deliver`, `cancel`, `config_apply`, `pause`, `resume`, `autonomy_pause`, `autonomy_resume`, `recover`, `storage_prune`, `service`, `token_create`, `token_revoke` (`operatorHumanOnly` in `internal/agentmcp/operator.go`). It offers `task_submit`, `task_resubmit`, `task_repin`, `trigger_run`, `approval_request_changes` and read-only tools, so an external coordinator may submit, follow, repin and ask for changes. `goworker mcp` exits 2 inside an agent step (`GOWORKER_AGENT_TOKEN_FILE` set).
- **A scoped token cannot decide, in the CLI either.** With one, the daemon answers `approve`, `reject`, `deliver`, `config apply`, `resume`, `pause`, `recover`, `storage prune`, `autonomy` and `token` changes with `PERSON_REQUIRED` (exit 6). It can cancel only the tasks it submitted.
- **With `operator.token` the CLI has no such list.** `approve`, `reject`, `deliver`, `config apply`, `resume`, `recover` and the other commands above work for any process that can read `operator.token`. Two commands ask on a terminal: `approve TASK` without `--hash` (y/N), and `deliver TASK` into a protected branch (its name). `--hash` and `--confirm-protected` skip the question, so pass them only for a person who decided.
- **The daemon identifies the token, not the person.** Audit events name `operator`, the scoped token, the agent, or `auto`. A process of the same OS user, such as an agent with a shell and `isolation: none`, can read `operator.token` or run the CLI and decide as `operator`. See [Residual risk](SECURITY.md#residual-risk).

So approve, reject, config apply, resume, recover and deliver are a person's decisions. Give an external agent a scoped token, never `operator.token`.

## Exit codes

See [Exit codes](../README.md#exit-codes) in the README. Notably 5 means no daemon, 6 means no valid operator token or an action that needs a person, and `watch` exits 0, 10, 11, 12 or 13 for `succeeded`, `failed`, `cancelled`, `interrupted` or `rejected`. `wait` exits 0 when its condition holds, 14 on timeout and 3 for a task that does not exist.

## Example with the fake agent

This needs Git 2.38 or later, `goworker` on your `PATH`, and no credentials. Run `goworker serve` in a first terminal after the `export` line, and the rest in a second.

```sh
export GOWORKER_STATE_DIR=/tmp/gw-demo
repo=$(mktemp -d)
git -C "$repo" init -q -b work
git -C "$repo" commit -q --allow-empty -m init
goworker init --dir "$repo"
perl -pi -e 's|^    check: .*|    check: {argv: ["/bin/sh", "-c", "echo ok > smoke-result.txt"], timeout: 10m}|' "$repo/goworker.yaml"
git -C "$repo" add . && git -C "$repo" commit -q -m manifest
echo '{"issue": "Demo."}' > /tmp/gw-demo-request.json
```

```sh
goworker serve
```

```sh
project=$(basename "$repo")
goworker config apply "$repo/goworker.yaml" --expect current
task=$(goworker submit fix-issue --project "$project" --input /tmp/gw-demo-request.json --key demo-1 | sed -n 's/^{"id":"\([^"]*\)".*/\1/p')
goworker next
goworker approve "$task"
goworker watch "$task"
goworker deliver "$task"
git -C "$repo" show work:smoke-result.txt
```

`next` shows the approval after the fake agent and the check finish. If it prints `Nothing needs you.`, run it again. If `watch` already ended `succeeded` because the rails approved low-risk work on their own, skip `approve`. `approve` asks y/N on a terminal; type `y`. `watch` ends with exit 0 when the task succeeds, and `deliver` merges `goworker/TASK` into `work`, the branch the task started from. The last command prints `ok`.

Related: [README quickstart](../README.md#quickstart-fake-smoke), [API](API.md), [Configuration](CONFIGURATION.md), [Architecture](ARCHITECTURE.md).
