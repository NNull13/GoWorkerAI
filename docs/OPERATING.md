# Operating GoWorkerAI

How to follow a task from submission to delivery in the terminal. If you have not run one yet, start with the [first task](../README.md#first-task-in-the-terminal).

## Every day

| To | Run |
| --- | --- |
| Give it work | `echo '{"task": "..."}' \| goworker submit implement --project PROJECT --input -` |
| See what needs you, with the command that resolves it | `goworker next`, or `goworker inbox` for the whole list |
| See the tasks | `goworker list` |
| Read a change before you decide | `goworker diff TASK` |
| Decide | `goworker approve TASK`, `goworker request-changes TASK --feedback "..."` or `goworker reject TASK --reason "..."` |
| Merge finished work into your branch | `goworker deliver TASK` |
| Give a conflicting delivery back to the team | `goworker resolve TASK` |
| See why a task failed and what its actions did | `goworker report TASK` shows each action's outcome, attempts, destination, who decided, and bounded input and output previews with credentials redacted. Corrected inputs are marked. Use `--json` for [structured history](API.md#task-report). |
| Stop starting work, and go on | `goworker pause`, `goworker resume` |

The workflow and its inputs, here `implement` and `task`, are those of the [starter team](../README.md#ready-made-teams). The rest of this page explains each step. `goworker help --agent` prints a condensed copy for an agent, `goworker guide` a [guide](../client/guide/AGENT_GUIDE.md) for one that starts from nothing, and `goworker mcp` sends the same text to its clients.

On a terminal the commands answer with text and name the command to run next. Into a pipe or a file, or with `--json` at the end, they print JSON, one value per line. A program should always add `--json`. `diff`, `logs`, `version` and `token create` print the same everywhere.

## The loop

1. **Publish the configuration** once, and after each change: `goworker config apply goworker.yaml`. It shows what changes first; `goworker config diff goworker.yaml` only looks. `goworker init` writes the first one. See [Configuration](CONFIGURATION.md).
2. **Submit.** `goworker submit WORKFLOW --project ID --input FILE` queues a task and prints it. The input is JSON of at most 64 KiB, and `--input -` reads it from stdin. Without `--input` it is `{}`. With `--key KEY`, repeating the command returns the same task. `--base TASK` starts from the work of [another task](CONFIGURATION.md#building-on-another-task). `--acceptance TEXT` says [when the work is accepted](CONFIGURATION.md#acceptance-criteria).
3. **Follow.**
   - `goworker watch TASK` shows events until the task ends. On a terminal it leaves out what tools answered; `--json` shows every event. `goworker status TASK` shows it once.
   - `goworker wait TASK... [--until attention|terminal] [--any|--all] [--timeout DURATION]` blocks until the tasks end. With `--until attention` it also ends when one needs a person: an approval, or a pause with no `resume_at`. That holds for the tasks that a waiting coordinator launched too, and `next_actions` then names the one that needs you. A pause that ends by itself is not attention. It prints each task, and in JSON one line per task, with `next_actions`.
   - `goworker logs TASK` lists the logs of its steps. `goworker logs TASK --step ID [--round N] [--repair N] [--tail BYTES]` prints the end of one, at most 64 KiB.
4. **See what needs you.** `goworker inbox` lists it in order, with the exact commands that resolve each item. After that it lists the finished work that is ready to deliver. `goworker next` prints only the first thing to do.
5. **Decide**, after `goworker approvals show TASK` and `goworker diff TASK`:
   - `goworker approve TASK` accepts the work. Without a terminal it needs `--hash HASH`, the full hash or at least 12 characters of it. When the rails block the change, it also needs `--reason TEXT`. For an [action](CONFIGURATION.md#actions), such as a merge or a mail, `approve` does it with the data shown. `--data FILE` corrects the data, `--skip` goes on without it, and `--done` says that it did happen. A protected branch needs `--confirm-protected BRANCH`.
   - `goworker request-changes TASK --feedback "..."` sends it back to the agent that did it, up to `max_revisions` times (default 2). The feedback is at most 8 KiB.
   - `goworker reject TASK --reason "..."` ends the task.
   - A pending approval that nobody decides expires after 24 hours by default, and the task fails.
6. **Deliver.** A finished task leaves its work on the local branch `goworker/TASK`. `goworker deliver TASK [--into BRANCH] [--squash|--merge] [--keep-branch] [--dry-run]` merges it with `BRANCH`, or with the default target, runs the project check on the result, and only then moves the branch. The default method is `--merge`. The task branch is deleted unless you pass `--keep-branch`. `--dry-run` only says whether the work merges. Delivery never pushes. A protected branch, `main` and `master` by default, needs its name. On a terminal the command asks you to type it. Without a terminal it needs `--confirm-protected BRANCH`. [Delivery](CONFIGURATION.md#delivery-into-a-branch) has the target, the check and the limits.

`goworker list --commit COMMIT` finds the task of a delivered commit. It needs at least 7 characters.

## Conflicting deliveries

`goworker resolve TASK [--into BRANCH]` gives a finished task whose work conflicts with a branch back to the team. `BRANCH` is by default the one of the last delivery. It queues a new task of the same workflow, with the same inputs and acceptance criteria, whose copy holds the approved work merged with the branch, conflict markers included. The agents are told which files conflict and to keep the intent of both sides. The new task passes the same checks, reviews and approvals as any other. `goworker status` shows `resolves` on the new task and `resolved by` on the original.

No branch moves until you run `goworker deliver NEWTASK`, also under `rails.git.integrate`: a resolution is never delivered automatically. Its work has the history of the target, so it lands with `--merge` and with `--squash`. With `--merge` the history also has the intermediate commit with the markers.

- Running the command again returns the same task while that task can still be delivered. When the work merges cleanly, or was already delivered, the command says so and creates nothing.
- If the new task fails, or is rejected or cancelled, run `goworker resolve TASK` again for a fresh one. It cannot be resubmitted or retried, because the copy would lack the merge. Recover an interrupted one with `goworker recover keep` or `discard`, then run `goworker resolve TASK`. If the branch moves again, the new task goes on with the merge it started with. When its own delivery conflicts, run `goworker resolve NEWTASK`.
- An approval of a change that still has conflict markers is blocked, so approving it needs a reason. Work with markers is never delivered: run `goworker resolve TASK` again.
- A file that was deleted or renamed on one side, or is binary, has no markers. The agents decide what it becomes, and the approval asks a person to check it. A workflow without an approval asks nobody, so read `goworker diff` before you deliver.

## Paused tasks

`goworker config diff goworker.yaml` names the unfinished tasks that a publication would stop. After reviewing permissions, run `goworker config apply goworker.yaml --repin` to move tasks this revision would stop and those already paused for `config_changed`. Running tasks finish their step first. Review any reopened approval under the new policy, even if you approved it before the task resumed. Tasks waiting for quota can go on sooner when usage shows room or another provider or model is available. The choice survives a daemon restart and applies only to this revision. The command lists moved tasks and explains any conflicts. Conflicts leave those tasks stopped but allow publication to succeed. Without `--repin`, use `goworker repin TASK` for each stopped task.

| Reason | Meaning | What to do |
| --- | --- | --- |
| `provider_limit`, `retry_window` | The provider refused work because its quota was spent. | Work resumes at `resume_at`, or sooner when usage shows room or another member of the role [can take the step over](CONFIGURATION.md#when-a-member-runs-out-of-quota). Run `goworker repin TASK` to check now or after publishing a provider change. If the step hits quota again after an early resume, it waits for the scheduled renewal. `goworker resubmit TASK --cancel` starts it afresh. |
| `login_required` | An agent CLI is signed out. | Sign in, then `goworker resume`. |
| `config_changed` | A published configuration changed the authority of the next step. | `goworker repin TASK` to go on under the new one, or `goworker cancel TASK`. |
| `decision_needed` | A decision of the workflow lacks a value, so the rules cannot tell which path to take. The task holds no place of its project meanwhile. | `goworker inbox` shows what is missing and the paths. `goworker choose TASK PATH` takes one, or `goworker cancel TASK`. |
| `answer_needed` | An agent asks for something that the task does not say. The task holds no place of its project meanwhile. | `goworker inbox` shows the question. `goworker answer TASK "..."`, or `goworker cancel TASK`. |
| `start_approval` | The [start approval](CONFIGURATION.md#start-approval) is on, and an agent, a trigger or a token created the task. | `goworker approve TASK`, or `goworker reject TASK --reason "..."`. |
| `budget` | A daily budget is spent. | Wait for the next day, or `goworker cancel TASK`. |

`goworker limits` shows how much of each provider's usage windows is used and when they reset, without spending tokens. `--refresh` asks for a new reading, which the next run of the command shows.

## When something goes wrong

| In the inbox | Meaning | What to do |
| --- | --- | --- |
| `failure`, task `failed` | A step or the check failed. | Read `goworker report TASK` and `goworker logs TASK`. Then `goworker resubmit TASK`, or `goworker handle TASK --note "..."` to dismiss it. |
| `failure`, "not allowed to read the project folder" | The system keeps the daemon out of that folder. macOS protects Documents, Desktop and Downloads. | Allow it in System Settings, Privacy & Security, Files and Folders, or move the project. Restart the daemon and run `goworker resubmit TASK`. |
| `failure`, task `interrupted` | The daemon could not finish the task safely, or was killed four times in the same step. The workspace stays for recovery. If the only problem was saving partial work from a failed task, other tasks in the project can still start. | `goworker recover show TASK`, then `goworker recover retry TASK`, `keep` or `discard`. |
| `delivery` | The merge conflicted, its check failed, or changes in your checkout of the target are in the way. The target did not move. | Fix it and repeat `goworker deliver TASK`. For a conflict, [give it back to the team](#conflicting-deliveries) with `goworker resolve TASK`, or merge the task branch into the target in your checkout with git and resolve it there. The item leaves the list while a task resolves it. Or dismiss it with `goworker handle TASK --note "..."`. |
| `trigger` | A trigger cannot read its mailbox, repository or branch, so nothing starts from it. | The reason says why. For a mailbox, create a new app password and run `goworker triggers password ID`. For GitHub, run `gh auth login`. |
| `coordinator` | A coordinator used every wake it may and keeps waiting. | `goworker status TASK`, or `goworker cancel TASK --tree` to stop it and its tasks. |
| `autonomy_paused` | Unattended work is stopped. | `goworker autonomy resume` |

After a stop, a crash or a power cut, start the daemon and the work goes on by itself. The daemon first ends the agents it had left running. Then each task that was running repeats the step it was in, on the changes already in its workspace. The steps before it do not run again. If one of those agents cannot be ended, it could still write. The daemon then marks the tasks `interrupted` and pauses all dispatch. Recover them, then run `goworker resume`.

## The daemon

One daemon per state directory owns the queue, the workspaces and a SQLite log. Every other command is a client of it.

- **State directory.** `--state-dir DIR` before the command, else `GOWORKER_STATE_DIR`, else `goworker` in your user configuration directory. The path of `DIR/hub.sock` can have at most 103 bytes on macOS and 107 on Linux. The daemon refuses a longer one, so use a short path.
- **Start.** `goworker serve` runs in the foreground. `goworker service install` runs it as a user service.
- **Stop.** `goworker stop` waits up to 30 seconds for the daemon to go. With tasks running it changes nothing, lists them and exits 4. `goworker stop --force` stops anyway, and each task repeats the step it was in when the daemon starts again. The service does not restart a daemon that you stopped. It starts again at the next login.
- **Operator token.** At each start the daemon writes a new token to `operator.token` in the state directory, and the commands read it from there. Never put it in a prompt, a log or an agent's environment. See [Operator token](SECURITY.md#operator-token).
- **External agents.** `goworker token create NAME` prints the path of a file with a token that cannot decide for you. Start the agent with `GOWORKER_OPERATOR_TOKEN_FILE` set to that path. See [Scoped tokens](SECURITY.md#scoped-tokens).

By default the daemon runs one task at a time, and a project has one unfinished task at a time. `max_slots` and the project's `max_parallel` raise both. A task that waits for your approval keeps its place in the project. When tasks wait because a project has no place left, `goworker status` and the **Tasks** board name the tasks that take the places and say which ones wait for your approval.

## Brakes

- `goworker pause [--reason TEXT]` starts no new work. Running tasks finish. `goworker resume` lifts it.
- `goworker autonomy pause` stops only unattended work: automatic approvals and deliveries, triggers, coordinator wakes and the tasks they launch. Your own commands keep working. `goworker autonomy resume` lifts it.
- `goworker cancel TASK` cancels a task, and `goworker cancel TASK --tree` also every task it launched.

To stop the daemon without cutting any step, run `goworker pause`, wait for the running tasks, and then `goworker stop`.

## What needs a person

Approving, rejecting, delivering, publishing the configuration, resuming and recovering are a person's decisions. What enforces it depends on the credential:

- **A scoped token** cannot do any of them. The daemon answers `PERSON_REQUIRED`.
- **The operator MCP server**, `goworker mcp`, does not offer them. It can submit, follow, repin and ask for changes.
- **`operator.token`** can do everything. The daemon identifies the token and not the person, so any process that reads that file decides as you. `--hash` and `--confirm-protected` skip the questions a terminal asks. Pass them only for a person who decided.

Give an external agent a scoped token, never `operator.token`. See [Residual risk](SECURITY.md#residual-risk).

## Exit codes

| Code | Meaning |
| --- | --- |
| 0 | Done, or accepted. `watch`: the task succeeded. |
| 1 | Any other failure: an internal error, a command stopped with Ctrl-C, or a confirmation you declined. |
| 2 | Invalid usage, input or configuration. |
| 3 | The task, approval or configuration does not exist. |
| 4 | Conflict: the state changed, an approval is stale, authority needs confirmation, a rule blocks it, or a trigger is over its rate limit. |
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
