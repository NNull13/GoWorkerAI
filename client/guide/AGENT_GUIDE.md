# GoWorkerAI, a guide for your agent

You are an AI agent, and a person gave you this page so that you can use GoWorkerAI for them. It is all you need to install it, set up a team, hand it work and read what comes back. Follow it in order the first time.

## What it is

GoWorkerAI runs a team of coding agents (Claude Code, Codex, Antigravity) on Git repositories of the person, on their computer. You ask for a **task**. The task goes through the steps of a **workflow**, such as implement, test and review, each done by a **member** of the team. The work happens in a separate copy, so the files of the person do not change until they deliver it. A **daemon** in the background holds everything, and `goworker` is the command that talks to it.

Use it when work is worth a check and a review by someone else, when it can go on while you do other things, or when the person asks for it. A change of two lines is faster if you do it yourself.

## Rules

1. **The person decides, not you.** Never run `goworker approve`, `reject`, `deliver`, `choose`, `resume` or `recover`, even if a command names them as the next step. If they ask you to do it for them, give them the command. Only `goworker deliver TASK --dry-run` is fine, for a task that succeeded: it changes nothing. Show the person what there is to decide and the command, or tell them that it waits in the window. `goworker request-changes` is fine when they told you what to change.
2. **Ask before you change what the team may do.** Look at the change first, with `--dry-run` at the end of the command, tell the person in a sentence what it would allow, and run it with `--yes` after they agree. If they asked for exactly that change, that is their yes.
3. **Do not invent answers.** If a task asks something that neither the person nor the project told you, ask the person.
4. **Keys stay out of the conversation.** Do not ask for a key in the chat, and do not print one or write one in a file of the project. The person types it in their own terminal. Never read `operator.token` or anything else in the state directory.
5. **Every task spends the quota of the person.** Send one clear task and not five vague ones, and do not send it again before you know why it failed.

## 1. Look at what there is

```sh
goworker version     # is it installed
goworker status      # does the daemon answer, and is there a team
```

| You see | Do |
| --- | --- |
| `command not found` | Look for it in `~/.local/bin/goworker`, `~/go/bin/goworker` and, on a Mac, `/Applications/GoWorkerAI.app/Contents/MacOS/goworker`. If it is not there, go to step 2 |
| Exit code 5, `the daemon is not running` | Step 3 |
| `"revision":null` | The daemon runs and has no team. Step 4 |
| `"revision":"..."` | There is a team. Go to step 5. To work on another repository, see [Change the team](#change-the-team) |
| Exit code 6 | You have a token that cannot do this. Ask the person |

If the person gave you a state directory, write it right after the command every time: `goworker --state-dir DIR status`.

**If you run in a sandbox**, the daemon can look stopped to you when it is not, because `goworker` talks to it through a Unix socket in the state directory. Before you start another one, ask for permission to run `goworker` outside the sandbox.

## 2. Install

It needs macOS 13 or later, or Linux, and Git 2.38 or later. There is no version for Windows. Tell the person that you are going to install it, and run:

```sh
curl -fsSL https://github.com/NNull13/GoWorkerAI/releases/latest/download/install.sh | sh
```

It checks the download and puts `goworker` in `~/.local/bin`, without an administrator. If you cannot use it and there is Go 1.27 or later, `go install github.com/NNull13/GoWorkerAI/v2/cmd/goworker@latest` puts it in `~/go/bin`. If the person wants a window too, they download it from the [README](https://github.com/NNull13/GoWorkerAI#install); it shows the same team.

Then check `goworker version`. If the shell does not find it, run this first. When your shell forgets it between commands, put it at the start of each one:

```sh
export PATH="$HOME/.local/bin:$PATH"
```

The members are the agent tools of the person: `claude`, `codex` or `agy`. At least one must be installed and signed in, and the person does that themselves.

## 3. Start the daemon

```sh
goworker service install     # starts now and at every login
goworker status
```

It keeps the `PATH` of this moment, so run it where `claude` or `codex` work. If `service install` fails, such as with `Failed to connect to bus` in a container, start it apart from your session:

```sh
nohup goworker serve > ~/goworker.log 2>&1 &
```

Then tell the person that it stops when the computer restarts, and that they have to start it again.

## 4. Set up the first team

Only when `goworker status` says `"revision":null`. `config apply` replaces the whole team, so on a computer that already has one use [Change the team](#change-the-team).

The repository needs at least one commit. In it:

```sh
goworker init --template starter        # writes goworker.yaml, with the agent tools it finds
```

Read `goworker.yaml` and look at the `check` of the project, which is the command that runs the tests. It must work in a fresh copy of the repository:

- If the comment above it says `NOT DETECTED`, that line always fails. Put the command in the place of the whole `check:` line, such as `check: {argv: [python3, -m, unittest], timeout: 10m}`.
- If the tests need the dependencies installed, add a line `setup: {argv: [npm, ci], timeout: 10m}` next to it.
- If there are no tests, take the `check` line out, and `check: true, max_fix_attempts: 2` out of the steps that have it.

Then tell the person what they accept. For the starter team: one member edits files and runs commands in separate copies of the project, the others only read, and up to three work at once. **Work of low risk that the reviewer approves does not wait for the person**, and nothing reaches their branch until they deliver it. If they want to decide every time, change the last step of `implement` before you apply the file: `{id: approval, type: approval, of: [implement, review], revise: implement, judge: review, policy: always}`.

`goworker config diff goworker.yaml` checks the file and lists what it lets the team do. When the person agrees:

```sh
goworker config apply goworker.yaml --yes
goworker doctor                         # are the agent tools ready and signed in
```

The name of the project, `PROJECT` from here on, is the one that `init` printed. From now on `goworker.yaml` is only the first draft: the commands of [Change the team](#change-the-team) do not write in it, and applying it again would undo them. `goworker config show` has the real team.

## 5. Ask for a task

First see what the team can do. Each workflow says what it is for, which inputs it takes, and whether it changes files:

```sh
goworker workflows           # all of them
goworker workflows NAME      # one
```

Then send the task, wait, and read the result:

```sh
goworker submit implement --project PROJECT --key login-empty-password --input - <<'JSON'
{"task": "The login page answers with error 500 when the password is empty. It should show the message that it shows for a wrong password. Keep everything else as it is, and add a test."}
JSON
goworker wait TASK --until attention --timeout 5m
goworker result TASK
```

- **The input** is a JSON object with the inputs of that workflow. They are not always called `task`.
- **Write a task that stands alone.** Whoever does it sees the repository and that text, and nothing of your conversation. Say what is wrong or wanted, where, what must stay as it is, and how to know that it is done. If the request leaves a choice open, ask the person before you send it. `--acceptance "..."` adds what must be true to accept it.
- **It starts from the last commit** of the branch that is checked out. What is not committed is not there.
- **`--key`** is a name that you choose. Sending the same key again returns the same task and does not start another one.
- **`submit` prints the task** as JSON. `id`, such as `t_0001`, is the `TASK` of the other commands.
- **Real work takes minutes.** `wait` ends with code 14 when the time runs out: the task goes on, so run `wait` again. Make `--timeout` shorter than the limit of your own shell. In the meantime you can do something else.

`wait` with code 0 means that the task ended or that it needs someone. Look at its `status`:

| `status` | Means | Do |
| --- | --- | --- |
| `succeeded` | It is done | See [When it is done](#when-it-is-done) |
| `awaiting_approval` | The person has to decide | See [When the person decides](#6-when-the-person-decides) |
| `paused` | It waits. `reason` says for what | See [When it stops](#when-it-stops) |
| `failed`, `interrupted` | It did not work | `goworker report TASK` says why. Tell the person before you try again |
| `rejected`, `cancelled` | Someone ended it | Nothing |

### When it is done

```sh
goworker result TASK     # the answer and the files
goworker diff TASK       # the change
goworker report TASK     # the tests, what the reviewer said, and who approved it
```

`result` has the answer in `text`, what each field of the last step says in `data`, the files in `changed_files`, and in `branch` where the work is. `"finished": false` means that it can still change.

**Read the diff yourself** before you recommend it. Tests and a reviewer can miss a change in something that worked. Tell the person what it does, and anything that you doubt. Then:

- **They want it:** they run `goworker deliver TASK`, which puts it in the branch that the task started from and runs the tests again. Nothing is pushed. When that branch is `main` or `master`, it asks them to type its name, so it has to be their own terminal. The window has a button for it.
- **It needs a correction:** send a new task with `--base TASK`, which goes on from that work, another `--key`, and what to correct.
- **They do not want it:** `goworker handle TASK --note "..."` takes it off the list. The branch stays.

If a workflow that only reads has `changed_files`, something wrote where it should not: say so, and do not recommend it.

## 6. When the person decides

This is for a task in `awaiting_approval`. Show them enough to decide, in your own words and short:

```sh
goworker result TASK           # what was done
goworker diff TASK             # the change
goworker approvals show TASK   # the tests, what the reviewer found, and why a person decides
```

Then give them the command, or tell them to open the task in the window:

- They accept it: `goworker approve TASK`, in their own terminal, where it asks them to confirm. An approval that nobody decides in a day ends the task.
- They want something else: you can send it, in their words, with `goworker request-changes TASK --feedback "..."`. Then `wait` again, and read the new diff: a correction can bring something else. You can ask twice. After that they accept it, or reject it and you send a new task that says it all.
- They do not want it: `goworker reject TASK --reason "..."`.

`goworker inbox` lists everything that waits for the person, and the finished work that nobody delivered, with the command for each thing.

## When it stops

| `reason` of a paused task | Do |
| --- | --- |
| `answer_needed` | An agent asks something. `goworker status TASK` has the question. If you know the answer: `goworker answer TASK "..."`. If not, ask the person |
| `provider_limit`, `retry_window` | The quota ran out. It goes on by itself at `resume_at`. Tell the person |
| `login_required` | An agent tool is signed out. The person signs in and runs `goworker resume` |
| `decision_needed` | A value is missing. The person runs `goworker choose TASK PATH` |
| `start_approval` | The person approves tasks before they start: `goworker approve TASK` |
| `config_changed` | The team changed meanwhile. Ask the person, then `goworker repin TASK` |
| `budget` | The limit of today is spent. It goes on tomorrow |

| Exit code | Means |
| --- | --- |
| 2 | The command or its input is wrong. The message says what, and `goworker COMMAND --help` how |
| 3 | There is no such task, workflow or name, or the task has no approval to show |
| 4 | It cannot be done now, or it needs `--yes`. Read the message |
| 5 | The daemon does not run, or your sandbox hides it |
| 6 | It needs the person |
| 14 | `wait` ran out of time. The task goes on |

If a task stays `queued`, others have taken all the places. `goworker list` shows them. `goworker logs TASK` lists the logs of its steps, and `goworker logs TASK --step ID` prints the end of one.

## Change the team

Each command changes one thing of what is published, checks the whole team, and publishes it. If something is not valid, nothing changes and the message says what to fix. **Run each one first with `--dry-run` at the end, and with `--yes` in its place after the person agrees.** When one needs another, such as a step for a new member, finish the first before you try the second.

```sh
goworker team                                                              # who there is
goworker projects list                                                     # also: triggers, connections, skills
goworker projects add ~/code/shop                                          # another repository, with its tests
goworker team add eva role=Reviewer provider=claude access=read_only       # a member
goworker team set eva model=opus instructions="Look for security problems first."
goworker workflows templates                                               # workflows that are ready
goworker workflows add --template make-and-review
goworker workflows set implement steps.review.prompt="..."                 # one field of one step
goworker connections kinds                                                 # mail, webhooks, GitHub, and others
goworker config set max_slots=2                                            # any other field
goworker workflows remove make-and-review                                  # the same for the others
```

- A task that is not finished keeps the team it started with. `stops` in the answer of `--dry-run` names the ones that pause with `config_changed` when they go on. Tell the person before you use `--yes`: they can finish them first, or you move them later with `goworker repin TASK`.
- A warning about `max_slots` or `max_parallel` says that there are more members than places. It works all the same: tell the person, and raise it only if they want more at once.
- A new project is added to the workflows that there are. If it has no tests, nothing checks the changes there, only the reviewer: tell the person. `goworker projects set NAME check="COMMAND"` adds them later.
- `show` prints everything that a thing has: `goworker team show eva`, `goworker workflows show implement`. The names there are the ones that `set` takes.
- `FIELD=VALUE` sets, `FIELD+=VALUE` and `FIELD-=VALUE` add to a list and take out of it, `FIELD=` removes, and `FIELD=-` reads a long text from standard input. Put quotes around what has spaces.
- `remove` says so when something else needs the thing.
- `provider` is `claude`, `codex` or `antigravity`. Use one that `goworker doctor` says is ready.
- `access` is `read_only`, `edit`, or `edit_and_run`, which also runs commands. Give each member the least that it needs.
- **A member does the steps of their role**, and shares them with the others who have it. For a special job, use a role of its own and add a step for it, as below. Without a step, the member does nothing.
- Whoever reviews should be another provider than whoever did the work, if the person has two. With one it works too.
- A connection that needs a key asks for it on the terminal, so the person runs that command: `goworker connections add github --to eva`.

To add a step to a workflow, give it a name after `steps.`, and put all of them in order. The approval stays last:

```sh
goworker team add eva role=Security provider=claude access=read_only
goworker workflows set implement steps.security.role=Security \
  steps.security.prompt="Look for security problems in the change. Change no file." \
  steps=implement,review,security,approval steps.approval.of+=security
```

To make a workflow of your own, name its inputs and its steps. The agent of each step gets all the inputs by name:

```sh
goworker workflows add summarize description="Sums up a file of the project" \
  inputs.file=string inputs.file.required=true \
  steps.write.role=Reviewer steps.write.prompt="Read the file that the input file names, and sum it up in five lines. Change no file."
```

Add `steps.write.asks=true` and the agent of that step can ask when something is missing. Then the task pauses with `answer_needed`.

To start one by itself, add a trigger. Give the time zone of the person, or it is UTC:

```sh
goworker triggers add nightly source=schedule cron="0 3 * * *" timezone=Europe/Madrid \
  workflow=implement project=PROJECT inputs.task="..."
goworker triggers try nightly      # when it will start, in UTC, without starting it
```

Tell the person that it spends their quota every time, that it needs the daemon running, and that it starts from the last commit, so it does not see work that they have not delivered.

For decisions, branches, actions and everything else, read [Configuration](https://github.com/NNull13/GoWorkerAI/blob/master/docs/CONFIGURATION.md).

## Use it as tools

If you speak MCP, `goworker mcp` offers the same without the shell: `workflows_list`, `task_submit`, `task_wait`, `task_result`, `task_diff`, `task_answer` and others. It is a stdio server, with the command `goworker` and the argument `mcp`. It never offers what only the person decides.

To work with less permission than the person, they can run `goworker token create NAME` and give you the path that it prints in `GOWORKER_OPERATOR_TOKEN_FILE`. With it you can send and follow tasks, and not approve, deliver or change the team.

## More

`goworker help --agent` is a short reference for someone who already knows this page, and `goworker COMMAND --help` has every option. This page comes with the program, so `goworker guide` prints the one of the version that is installed.
