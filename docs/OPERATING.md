# Operating GoWorkerAI

From submission to delivery with the `goworker` command. `goworker help --agent` prints a condensed copy for an agent, and `goworker mcp` sends the same text to its clients.

## The daemon

One daemon per state directory owns the queue, the workspaces and a SQLite log. Every other command is a client of it.

- **State directory.** `--state-dir DIR` before the command, else `GOWORKER_STATE_DIR`, else `goworker` in your user configuration directory. Use a short absolute path: it holds the socket `hub.sock`.
- **Start.** `goworker serve` runs in the foreground; `goworker service install` runs it as a user service.
- **Stop.** `goworker stop` returns when the daemon has gone. With tasks running it changes nothing, lists them and exits 4; `goworker stop --force` stops anyway, and each task repeats the step it was in when the daemon starts again. Under the service, the daemon starts again at the next login.
- **Operator token.** At each start the daemon writes a new token to `operator.token` in the state directory (mode 0600), and the commands read it from there. Never put it in a prompt, a log or an agent's environment.
- **External agents.** `goworker token create NAME` prints the path of a file with a token that cannot decide for you. Start the agent with `GOWORKER_OPERATOR_TOKEN_FILE` set to that path. See [Scoped tokens](SECURITY.md#scoped-tokens).

By default the daemon runs one task at a time, and a project has one unfinished task at a time. `max_slots` and the project's `max_parallel` raise both.

## The loop

1. **Publish the configuration** once, and after each change: `goworker config apply goworker.yaml`. `goworker init` writes the first one. See [Configuration](CONFIGURATION.md).
2. **Submit.** `goworker submit WORKFLOW --project ID --input FILE` queues a task and prints it. With `--key KEY`, repeating the command returns the same task. `--base TASK` starts from the work of [another task](CONFIGURATION.md#building-on-another-task).
3. **Follow.**
   - `goworker watch TASK` shows events until the task ends; `goworker status TASK` shows it once.
   - `goworker wait TASK... [--until attention|terminal] [--any|--all] [--timeout DURATION]` blocks until the tasks end or, with `--until attention`, until one needs a person. It prints one JSON line per task, with `next_actions`. A pause that ends by itself is not attention.
   - `goworker logs TASK` lists the logs of its steps, and `goworker logs TASK --step ID [--round N] [--repair N] [--tail BYTES]` prints the end of one, at most 64 KiB.
4. **See what needs you.** `goworker inbox` lists it in order, with the exact commands that resolve each item. `goworker next` prints only the first.
5. **Decide**, after `goworker approvals show TASK` and `goworker diff TASK`:
   - `goworker approve TASK` accepts the work. Without a terminal it needs `--hash HASH`, the full hash or at least 12 characters of it.
   - `goworker request-changes TASK --feedback "..."` sends it back to the agent that did it, up to `max_revisions` times (default 2).
   - `goworker reject TASK --reason "..."` ends the task.
6. **Deliver.** A finished task leaves its work on the local branch `goworker/TASK`. `goworker deliver TASK [--into BRANCH] [--squash|--merge]` merges it into the branch the task started from, or into `BRANCH`, runs the project check and deletes the task branch. `--dry-run` only says whether it can. It never pushes. For a protected branch, `main` and `master` by default, it asks you to type the name; without a terminal it needs `--confirm-protected BRANCH`. See [Delivery](CONFIGURATION.md#delivery-into-a-branch).

`goworker list --commit COMMIT` finds the task of a delivered commit.

## Paused tasks

| Reason | Meaning | What to do |
| --- | --- | --- |
| `provider_limit`, `retry_window` | The provider's quota is spent. | Wait: it goes on at `resume_at`. `goworker resubmit TASK --cancel` starts it afresh. |
| `login_required` | An agent CLI is signed out. | Sign in, then `goworker resume`. |
| `config_changed` | A published configuration changed the authority of the next step. | `goworker repin TASK` to go on under the new one, or `goworker cancel TASK`. |
| `budget` | A daily budget is spent. | Wait for the next day, or `goworker cancel TASK`. |

## When something goes wrong

| In the inbox | Meaning | What to do |
| --- | --- | --- |
| `failure`, task `failed` | A step or the check failed. | Read `goworker report TASK` and `goworker logs TASK`. Then `goworker resubmit TASK`, or `goworker handle TASK --note "..."` to dismiss it. |
| `failure`, task `interrupted` | The daemon could not finish the task safely, or was killed four times in the same step. Its workspace is kept and its project is held: no other task of the project starts. | `goworker recover show TASK`, then `goworker recover retry TASK`, `keep` or `discard`. |
| `delivery` | The merge conflicted or its check failed. The target did not move. | Fix it and repeat `goworker deliver TASK`, or dismiss it with `goworker handle TASK --note "..."`. |
| `autonomy_paused` | Unattended work is stopped. | `goworker autonomy resume` |

After a stop, a crash or a power cut, start the daemon and the work goes on by itself. The daemon first ends the agents it had left running. Then each task that was running repeats the step it was in, on the changes already in its workspace; the steps before it do not run again. If one of those agents cannot be ended, it could still write, so the daemon marks the tasks `interrupted` and pauses all dispatch: recover them, then run `goworker resume`.

## Brakes

- `goworker pause [--reason TEXT]` starts no new work; running tasks finish. `goworker resume` lifts it.
- `goworker autonomy pause` stops only unattended work: automatic approvals and deliveries, triggers, coordinator wakes and the tasks they launch. Your own commands keep working. `goworker autonomy resume` lifts it.
- `goworker cancel TASK` cancels a task, and `goworker cancel TASK --tree` also every task it launched.

To stop the daemon without cutting any step, run `goworker pause`, wait for the running tasks, and then `goworker stop`.

## What needs a person

Approving, rejecting, delivering, publishing the configuration, resuming and recovering are a person's decisions. What enforces it depends on the credential:

- **A scoped token** cannot do any of them: the daemon answers `PERSON_REQUIRED`. It can cancel only the tasks it submitted.
- **The operator MCP server**, `goworker mcp`, does not offer them. It can submit, follow, repin and ask for changes.
- **`operator.token`** can do everything. The daemon identifies the token and not the person, so any process that reads that file decides as you. `--hash` and `--confirm-protected` skip the questions a terminal asks: pass them only for a person who decided.

Give an external agent a scoped token, never `operator.token`. See [Residual risk](SECURITY.md#residual-risk).

## Exit codes

| Code | Meaning |
| --- | --- |
| 0 | Done, or accepted. `watch`: the task succeeded. |
| 1 | Internal error. |
| 2 | Invalid usage, input or configuration. |
| 3 | The task, approval or configuration does not exist. |
| 4 | Conflict: the state changed, an approval is stale, authority needs confirmation, or a rule blocks it. |
| 5 | The daemon is not running. |
| 6 | Not allowed: no valid token, or an action that needs a person. |
| 10, 11, 12, 13 | `watch`: the task ended `failed`, `cancelled`, `interrupted` or `rejected`. |
| 14 | `wait`: the time ran out. |

## Example with the simulated agent

It needs Git, `goworker` on your `PATH`, and no credentials. The check writes a file, so there is something to approve and deliver.

```sh
export GOWORKER_STATE_DIR=/tmp/gw-demo
repo=$(mktemp -d)
git -C "$repo" init -q -b work
git -C "$repo" commit -q --allow-empty -m init
goworker init --dir "$repo"
perl -pi -e 's|^    check: .*|    check: {argv: ["/bin/sh", "-c", "echo ok > result.txt"], timeout: 10m}|' "$repo/goworker.yaml"
goworker serve &
sleep 1
goworker config apply "$repo/goworker.yaml"
task=$(echo '{"issue": "Demo."}' | goworker submit fix-issue --project "$(basename "$repo")" --input - | sed -n 's/^{"id":"\([^"]*\)".*/\1/p')
goworker wait "$task" --until attention
goworker approve "$task"
goworker wait "$task"
goworker deliver "$task"
git --no-pager -C "$repo" show work:result.txt
goworker stop
```

`approve` asks on a terminal: type `y`. The last `git` command prints `ok`.
