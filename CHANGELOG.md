# Changelog

## 2.0.1 - 2027-01-02

### Added

- **Triggers, step by step.** A [new guide](docs/TRIGGERS.md) connects each kind of trigger from the window: schedules, commits, GitHub, Gmail, iCloud and other mail, other workflows, and requests from other programs. It says how to get the app password of Gmail, and what to check when a trigger does not start.
- **Other agents can use your team.** `goworker workflows`, or the `workflows_list` tool, says what each workflow is for, what it asks for and what it gives back. `goworker result`, or `task_result`, has the answer of a task with its files and links. The API has `GET /workflows` and `GET /tasks/{id}/result`.
- **An agent can ask.** With **Ask when something is missing** (`asks: true`) a task stops with a question in place of guessing. You answer in the window or with `goworker answer`, or the agent that asked for the work answers with `task_answer`, and the task goes on.
- **Set up everything from the terminal.** `goworker team`, `workflows`, `triggers`, `projects`, `connections` and `skills` now add, change and remove what the window does, without writing YAML: `goworker team add ana role=Writer provider=claude access=edit`. `--dry-run` shows the change first. `goworker config set` changes any other field, and `goworker team work` says how each member did. See [Changing it from the terminal](docs/CONFIGURATION.md#changing-it-from-the-terminal).
- **A guide for your agent.** In **Settings**, **Copy the guide for your agent** copies a page to paste in the chat of Claude Code, Codex or another agent. With it the agent installs GoWorkerAI, sets up the team, asks for work and reads the results, and knows what only you decide. `goworker guide` prints the same page. It matches the version you have and holds no keys.
- **Workflows ready to add.** `goworker workflows add --template` has nine, among them three new [examples](examples/README.md): do and review, review a pull request, and answer a mail.
- **Descriptions** of a workflow and of its inputs, in the editor and the configuration. People see them in **New task**.
- **Workflows end in actions.** A new step merges the work, opens a pull request, takes one out of draft, or uses a mail, a webhook or a tool of yours. Put several in a row, such as open a pull request and tell a channel.
- **You approve exactly what will happen.** The approval of an action shows its data and what it changes. Correct the data, go on without it, or say no. It can also ask only when a rule is met, or never.
- **Only what failed is tried again.** When one of several actions fails, the task waits and asks about that one. What was done is not repeated.
- **Pull requests, if you allow them.** They use your `gh` and need `rails.git.push: allow`. Nothing is pushed by default.
- **From the terminal**, `goworker approve` takes `--data`, `--skip`, `--done` and `--confirm-protected`. The API has the same in `POST /approvals/{id}`.
- **Claude Code follows the rules of your project.** Agents on Claude Code get the `CLAUDE.md` of the project, or its `AGENTS.md`, with the files that it imports. The options that keep the hooks of a repository off had also left these rules out; the hooks stay off. The rules come from the commit where the task starts, so a pull request under review cannot change them. See [Claude Code](docs/CONFIGURATION.md#claude-code).
- **Dependencies reviewed.** The YAML reader moves to its maintained successor, `go.yaml.in/yaml/v3`; the previous one is archived. SQLite runs again with the exact `modernc.org/libc` version that it is validated with. The window uses Wails 3.2.0.
- **Codex and Antigravity follow the same rules.** They now get the `CLAUDE.md` of the project too, or its `AGENTS.md`, when a conversation starts. Files that an agent already reads by itself are not repeated.
- **Install it with a download.** A `.dmg` for Mac, and a `.deb` or an AppImage for Linux, on Intel, AMD and ARM: no terminal, Go or compiler. The Mac app is not notarized yet, so macOS asks you to allow it once. See [Install](README.md#install).
- **One line for servers.** `install.sh` finds out the system, checks the download and installs or updates `goworker` without an administrator.
- **Help with what is missing.** On the first start, each agent tool that is not installed shows the command of its maker, with a button to copy it. Without Git, the window says so instead of refusing the folder.
- **The README says why to choose GoWorkerAI.** It starts with what it is good at, when another tool fits better, and what to know before you start.
- **See it in a minute.** The README has a short video of a task, from the request to your branch.
- **Pick the model from a list.** The team editor shows the models that your own Codex, Claude Code and Antigravity offer, so new ones appear by themselves. You can still write another ID. `goworker models` prints the same list.
- **Why tasks wait in the queue.** When a project has no place left, `goworker status` and the **Tasks** board name the tasks that take the places, and link first to the ones that wait for your approval.
- **The report tells what went out.** The report of a task, in the window and in `goworker report`, lists each action with what it did, when, and who approved it.
- **Your branch names.** `open_pull_request` takes `branch`, so that the work goes to `fix/login` instead of `goworker/t_0001`. It never writes over a branch that the task did not make.
- **Choose how hard an agent thinks.** Each profile takes an `effort`, from `low` to `max`, and the window offers the ones that its model has. The report says which one each step used.
- **Measured results.** [Benchmarks](docs/BENCHMARKS.md) has how often the tasks came out right, how long they took and how GoWorkerAI recovers, with the setup and the limits of each number.

### Fixed

- **The evaluation sees what was sent.** `goworker eval` counted a case that had to stop as correct even when the run had already sent a mail. Such a run is now a silent failure, and each result lists the outside tools it used in `acted`.
- **Large files no longer stop a project.** A task that made a video or another binary file over 4 MiB was interrupted and held its project. Now it goes on and the evidence names the file by its content. Work that fails and does not fit in a patch stays on the branch `goworker/TASK-recovered`.
- **A retry keeps your corrections.** When an action failed after you corrected its data, the next try went back to the first values and could send the wrong ones. Now it shows and sends the last ones you approved, also after a restart. It asks again if the work or the target changed.
- **The whole message on a phone.** The text of an action that waits for your approval uses the whole width and is as tall as what it says, also while you correct it.
- **Small things for other agents.** `goworker answer` and `goworker choose` end with code 4, not 1, when the task does not wait for it. Over MCP, `approval_show` takes the ID of a task too, and the new `task_diff` shows its change. A list says with `inputs_clipped` that it left part of the inputs out.
- **Going back to an older version.** The first start of this one upgrades the database and keeps the old one as `state.sqlite.v14.bak`. A program that finds a database newer than itself now names the copy to go back to. See [Upgrade](docs/SERVICE.md#upgrade).
- **Agents answer in your language.** Without `language` in the configuration, every agent was told to write in English, also to answer a customer who wrote in Spanish. Now they use the language of the request. Set `en` or `es` to fix one.
- **Tools says who uses each one.** A tool used by an action of a workflow showed "Nobody uses it" and could be deleted. Now **Tools** names the workflow, and the tool cannot be deleted or turned off while it is in use.
- **A failed check says what went wrong.** The window shows the first line of the output that explains it, such as `./greet.go:7:6: Bye redeclared in this block`. A task that only has actions no longer shows an empty **What changed**.
- **Only the words of the agent are passed on.** Mails, webhooks, other workflows and later steps no longer get internal lines such as `[codex] turn.completed`. A task that ends well has no reason, in place of "no changes to deliver".
- **The log of a task keeps its events when many agents work at once.** They were lost when the database was busy for five seconds. Each write is now faster as the history grows, and if something is left out the log says how much.
- **Antigravity runs commands again on Linux.** `agy` 1.6.7 reads `/proc/self/exe` before each command, and its sandbox had no `/proc`, so every command failed. Now the sandbox has a new `/proc` that shows only its own processes or, where the system refuses that, as in most containers, only a link to `agy`.
- **New task says what a workflow does.** It names each action and says whether it asks you first, and it counts the agents on the path with the most. A workflow that only sends a message no longer shows "0 agents".
- **A GitHub trigger misses nothing after you save it.** A label or a pull request that came later in the same minute was passed over without a word. Now it starts its task.
- **A full disk stops only its task.** When the unfinished work of a task cannot be saved, the other tasks of the project go on. The task stays in the inbox until you recover that work. Submitting or approving without space now says so, and that nothing already saved was lost.
- **No more repeated messages by mistake.** When the connection broke while a webhook, a mail, a code tool or an MCP tool was sending, the action said that it had failed, and trying again could send it twice. Now it asks you whether it happened.
- **Read only means read only.** If an agent with read-only access changes files anyway, its task fails and names them. Nothing of it reaches later steps or the delivery, and the work of the earlier steps is kept.

## 2.0.0 - 2026-12-27

A new program. Version 1 was a framework of workers that called a language model itself. Version 2 runs the agent tools you already have (Claude Code, Codex and Antigravity) on your Git repositories, and you decide what lands. Nothing of a version 1 configuration carries over; its code stays in the history of `master`.

### What it does

- **Tasks is a board** of four columns (pending, in progress, waiting for you, finished) with a card for each task and a timeline of what each one did. Drag a card, or use its menu or the keyboard, to deliver, approve, ask for changes or retry; a column that cannot take it says why.
- **One task, checked and reviewed.** An agent works in a separate copy of the project, your tests run, a second agent reviews the change, and repairs go back to the first one.
- **Bigger goals.** A coordinator splits the goal into tasks, follows them and stops when it is done, within limits of tasks and time.
- **Workflows call workflows.** A workflow can send work to another one, as one task or one for each item of a list, and by default waits for the results. You set it up in the editor or in the configuration file.
- **Branches at the same time.** A workflow can run two to eight branches at once, each in its own copy, and join their changes; if two change the same lines, it stops and says where each work is. The editor draws them, and the template **Review from several angles** starts from one.
- **Split into many.** The template **Split a task** divides a task into independent ones and sends each to the workflow you choose. The sample team comes with it, as `split-task`.
- **First start.** Begin with a sample team or with an empty one, with your projects or without any yet. In a browser, **Choose folders…** lists the folders of the computer where GoWorkerAI runs, and **Clone from a URL…** brings a repository there with the access to Git that it has.
- **You decide.** Low-risk work that the reviewer approves goes on; the rest waits for you with the diff, the tests and the reason. Autonomy can be stricter, and one button or command pauses it.
- **Delivery is yours.** Finished work is one commit on a `goworker/` branch. Another branch moves only when you deliver, after the tests run on the merged result. Nothing is pushed.
- **Rails.** Rules for protected paths, secrets, size of a change and branches hold for every agent, and a blocked change needs a person and a reason.
- **It carries on.** After a restart, a crash or a power cut, work continues from the step it was in. A usage limit pauses a task until it lifts, or another account, provider or member of the same role takes over, also for the changes that a review asked for.
- **A window and a terminal**, in English and Spanish, over the same local API, plus tools for other agents (MCP).
- **Webhooks, ready to use.** In **Tools**, **Connect a service**, **Webhook** sends to Slack, Discord, n8n, Zapier or any address of yours: paste it, say what it is for and send a test. Members and workflow steps can use it, without code.
- **The Cockpit** is for deciding: first what waits for you, failed or is ready to deliver, each with its reason and one button; then one row per task at work, the providers, and a flight log of what happened. You can hide the free members, the providers and the log. The bell keeps decisions apart from notices: postpone a decision, dismiss a notice, or send a delivery with conflicts back to the team.
- **Tasks in lists.** The Tasks tab has four groups, with what needs you first and the finished ones folded. Each row says what to do or who works, and shows the steps by name. The page of a task puts the reason and the buttons together: your decision with the checks and the review, or why it failed with **Try again**.
- **Settings at a glance.** The drawer puts connection and resume at the top, keeps Save with the project commands, and folds away connection details and setup sharing.
- **The Team tab** shows a card per member with their role, what they do now, how well their work goes, provider and permissions. Select the status to open the current task or the results to see past work.
- **The Providers tab** shows each provider's limits and when they renew, and the tokens by model for today, 7 or 30 days. It reads what the hub recorded and spends no tokens. `GET /usage` lists the same numbers in `models`.
- **Quota at a glance.** For Claude Code, Codex and Antigravity, the Cockpit and `goworker limits` show how much of each usage window is used, when it renews and which members stop without it. Reading it uses no tokens.
- **Triggers** start tasks on a schedule, when a branch gets commits, when a pull request opens, when a GitHub issue gets a label, when an email arrives, or from a script. You set them up inside each workflow.
- **Workflows and Tools at a glance.** Each workflow is a card that draws its steps, with the review that sends work back, and says what starts it; the triggers are below the cards. Tool rows keep their status next to their name and show when code needs your review.
- **Where it runs.** macOS and Linux, amd64 and arm64: as a service of your user, on another machine through SSH, in Docker and, experimental, in Kubernetes.

### Know before you use it

- Agents run as your own user. GoWorkerAI does not contain a hostile process of that user: see [Security](docs/SECURITY.md).
- The window is built from source. The released command for macOS is not notarized.
- One daemon per state directory, and no network listener: another machine is reached through SSH.
- Antigravity works on macOS, and on Linux with Bubblewrap installed at `/usr/bin/bwrap`.
- Results with real agents, with their failures and limits: [Validation of 2.0.0](docs/validation/v2.0.0.md).
