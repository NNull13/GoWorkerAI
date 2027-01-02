# GoWorkerAI

**Leave coding agents working on your Git repositories, and decide what lands.**

GoWorkerAI gives a task to the agent tools you already have (Claude Code, Codex and Antigravity), runs your tests, has a second agent review the change, and asks you when it matters. It runs on your computer or your server, with a window and a terminal. It calls no model API itself and needs no account of its own.

![The Cockpit: what waits for your decision, who is working, how much quota each provider has left, and what happened](docs/images/cockpit.png)

![One minute of GoWorkerAI: you describe a task, an agent does it, the tests run, a second agent reviews it, and you approve and deliver it](docs/images/demo.webp)

_One minute, from the request to your branch. Recorded with a demo project and simulated agents. [Download it in full size](docs/images/demo.mp4?raw=true) (MP4, 3 MB)._

[Install](#install) · [First task](#first-task-in-the-window) · [Is it for you?](#is-it-for-you) · [Documentation](#documentation)

## Why GoWorkerAI

- **You can walk away.** When a provider's usage limit ends, the task goes on by itself. You can also let another account, provider or team member [take it over](docs/CONFIGURATION.md#when-a-member-runs-out-of-quota) in the middle of a step. After a crash or a power cut, work goes on from the step it was in.
- **The steps are rules, not a prompt.** The program runs your tests and calls the reviewer. An agent cannot skip them by saying that it is done.
- **One provider can check another.** With Claude Code and Codex, the ready-made teams have one review the work of the other.
- **Nothing lands behind your back.** Agents work in a separate copy of your project. By default a branch of yours moves only when you deliver, and nothing is pushed.
- **You can see what happened.** Each step, decision, diff and test result is recorded on your machine, with who decided it.

This has been tried, with its limits written down. In one run with simulated agents, the program was killed 6 times across 110 tasks, and nothing was lost or repeated. The [validation of 2.0.0](docs/validation/v2.0.0.md) has that run, the ones with real agents, and what nobody has tried yet.

## How it works

1. **You write a task**, such as "the export fails with an empty list".
2. **An agent does it** in a separate copy of your project. Your files are not touched.
3. **Your tests run.** If they fail, the agent tries again.
4. **A second agent reviews the change**, and can send it back.
5. **You decide** when the change is risky or the reviewer has doubts. You see the diff first.
6. **You deliver it** to your branch. Nothing is pushed unless you allow it.

A workflow can also end in [actions](docs/CONFIGURATION.md#actions): merge the work, open a pull request or take it out of draft, send a mail, tell a channel, or use a tool of yours. Each one shows you exactly what it will do and waits for your yes.

A workflow can also start by itself: on a schedule, with new commits, a GitHub issue, a pull request or a mail, or when another program asks. [Connect a trigger](docs/TRIGGERS.md) goes step by step, Gmail included.

For something bigger, write the goal instead: a coordinator splits it into tasks like this one and follows them until it is done.

Work goes on in the background when you close the window.

## Is it for you?

It fits if you already pay for one or more coding agents, have a project with tests, and want to hand over work and come back to decide.

Other tools may fit you better:

| If you want | Look at |
| --- | --- |
| One quick change while you watch | Your agent, directly. Here each task also goes through tests and a review, which takes longer and uses more of your quota. |
| Several sessions of one provider, with nothing else to install | [Claude Code](https://code.claude.com/docs/en/agents) and [Codex](https://learn.chatgpt.com/docs/environments/git-worktrees) run work in parallel in separate copies of a repository, and both have scheduled tasks. |
| Work in the cloud, with your computer off | [Scheduled tasks in Claude Code](https://code.claude.com/docs/en/routines), which run on Anthropic's servers. GoWorkerAI needs a machine that stays on, yours or a server. |
| To talk to many agents at once from one screen | [Conductor](https://www.conductor.build/docs), a Mac app, or [Claude Squad](https://github.com/smtg-ai/claude-squad), in the terminal. Both work with more agents than GoWorkerAI. |

Those tools are mostly built around conversations with an agent. GoWorkerAI is built around a task that goes through fixed steps and waits for you to deliver it. Their pages were read in January 2027, and they change often.

Know this before you start:

- There is no version for Windows.
- Agents run as your own user, so use it with projects you trust. See [Safety](#safety).
- It has not been measured whether a team does better work than one agent alone. [`goworker eval`](docs/EVALS.md) lets you compare them on your own cases.

## Install

You need macOS 13 or later, or Linux, on a 64-bit Intel, AMD or ARM computer, and Git 2.38 or later, or 2.41 to run branches at the same time. For real work you also need at least one of the agent tools, installed and signed in; the window helps you with that. Without any, a simulated agent shows how it works and changes nothing.

**The window.** Download the file for your system and open it:

| System | File | Then |
| --- | --- | --- |
| Mac | [GoWorkerAI-mac.dmg](https://github.com/NNull13/GoWorkerAI/releases/latest/download/GoWorkerAI-mac.dmg) | Drag GoWorkerAI to Applications and open it from there. |
| Ubuntu 24.04, Debian 13, or later | [.deb for Intel and AMD](https://github.com/NNull13/GoWorkerAI/releases/latest/download/GoWorkerAI-linux-amd64.deb) · [for ARM](https://github.com/NNull13/GoWorkerAI/releases/latest/download/GoWorkerAI-linux-arm64.deb) | Install it with a double click, or with `sudo apt install ./GoWorkerAI-linux-*.deb`. |
| Another Linux | [AppImage for Intel and AMD](https://github.com/NNull13/GoWorkerAI/releases/latest/download/GoWorkerAI-linux-amd64.AppImage) · [for ARM](https://github.com/NNull13/GoWorkerAI/releases/latest/download/GoWorkerAI-linux-arm64.AppImage) | Allow it to run as a program in its properties, and open it. |

The Mac app is not signed with an Apple account, so the first time macOS refuses to open it. Go to **System Settings > Privacy & Security**, and choose **Open Anyway** next to GoWorkerAI.

**The command alone**, for a server or to work from the terminal:

```sh
curl -fsSL https://github.com/NNull13/GoWorkerAI/releases/latest/download/install.sh | sh
```

It finds out your system, checks the download, and puts `goworker` in `~/.local/bin` without asking for an administrator. Run it again to update. The commands below are written as `goworker`. The `.deb` installs it too, and the [desktop guide](desktop/README.md#install-it) says where the other downloads keep theirs.

**From source**, with [Go](https://go.dev/dl/) 1.27 or later: clone the repository and run `scripts/start.sh`. It says what is missing, builds the window and the command into `dist/`, and opens the window.

## First task in the window

1. Choose your repository. It needs at least one commit.
2. Confirm the team that the window proposes from the agent CLIs you have signed in to, and click **Start**.
3. Describe the work in **New task**.
4. If it appears on top of the Cockpit as **To decide**, open it with **Review**, read the diff and the test result, and click **Approve**. Low-risk work that the reviewer approves does not wait for you.
5. Click **Deliver to BRANCH** to merge it.

The daemon goes on working when you close the window; `goworker stop` stops it. See the [desktop guide](desktop/README.md).

## Ready-made teams

You do not have to configure a team. The window proposes the starter one, and `goworker init` writes any of these into `goworker.yaml`:

| Team | Who is in it | Use it |
| --- | --- | --- |
| `starter` | Coordinator, implementer, reviewer | To begin. It is the one of the window. |
| `coordinator` | The same roles, plus a designer, a frontend implementer and a helper for small changes | When one implementer is not enough. |
| `basic` | A simulated agent that changes nothing | To look around without an account. |

They use the agent tools that `init` finds. With both Claude Code and Codex, one reviews the work of the other.

## First task in the terminal

In your repository:

```sh
goworker init --template starter       # writes goworker.yaml: your project and the team
goworker service install               # or run goworker serve in another terminal
goworker config apply goworker.yaml    # says what the team may run, and asks
echo '{"task": "The export fails with an empty list."}' | goworker submit implement --project PROJECT --input -
goworker wait TASK --until attention
goworker next                          # what needs you, and the command that resolves it
goworker deliver TASK                  # merges the finished work into your branch
```

`PROJECT` is the name that `init` prints, and `TASK` the ID that `submit` prints. For a big goal, submit `{"goal": "..."}` to `big-goal`. `goworker doctor` checks that your agent tools are ready.

**With your agent.** In the window, **Settings**, **Copy the guide for your agent** copies a [page](client/guide/AGENT_GUIDE.md) to paste in the chat of Claude Code, Codex or another agent, and `goworker guide` prints it. With it your agent sets up the team, asks for work and reads the results. What needs your approval still waits for you.

Everything that the window sets up has a command too, such as `goworker team add`, `goworker workflows add` and `goworker connections add`. See [Changing it from the terminal](docs/CONFIGURATION.md#changing-it-from-the-terminal).

[Operating GoWorkerAI](docs/OPERATING.md) covers the rest: following tasks, asking for changes, pauses and recovery.

## Keep it running

`goworker service install` runs the daemon in your user session and starts it at login. Run it again after you upgrade `goworker` or change your `PATH`, when no task is running. `goworker service status` shows its state and `goworker service uninstall` removes it.

| To run it | Read |
| --- | --- |
| On a Linux server: restarts, disk, upgrades, backups | [Service](docs/SERVICE.md) |
| On another machine, used from yours through SSH | [Remote](docs/REMOTE.md) |
| In a container | [Docker](docs/DOCKER.md) |
| In a cluster (experimental) | [Kubernetes](docs/KUBERNETES.md) |

## Safety

- Each task works in a separate Git repository without a remote. Only the files of a finished task reach yours, as one commit on a `goworker/` branch.
- Another branch moves only when you deliver, or when a rule you wrote does. `main` and `master` are protected: you repeat the name, and the project check always runs first.
- Agents never receive the token that approves and delivers. External programs get one that can submit and follow work but not decide.
- Agents run as your own user. None of this stops a hostile process of that user, so give command access only to agents and projects you trust.

[Security](docs/SECURITY.md) has the details and the remaining risk.

## Uninstall

Finish or cancel the open tasks, then run `goworker service uninstall` and `goworker stop`. Delete:

- the state directory: `~/Library/Application Support/goworker` on macOS, `~/.config/goworker` on Linux;
- on macOS, what the window keeps in `~/Library/WebKit/goworker-desktop` and `~/Library/Caches/goworker-desktop`;
- the app, the AppImage or the `goworker` binary, and the checkout if you built it. The `.deb` goes with `sudo apt remove goworkerai`.

In each project, `git branch --list 'goworker/*'` shows work you did not merge, and `goworker.yaml` is its configuration. Both are yours to keep or delete.

## Documentation

To use it:

| Page | What it covers |
| --- | --- |
| [Desktop](desktop/README.md) | The window |
| [Operating](docs/OPERATING.md) | The terminal: from submission to delivery, pauses, recovery |
| [Triggers](docs/TRIGGERS.md) | Step by step: schedules, commits, GitHub, Gmail and other mail, requests from other programs |
| [Configuration](docs/CONFIGURATION.md#common-changes) | The usual changes to `goworker.yaml`, and then every field |
| [Examples](examples/README.md) | Complete manifests to copy |
| [Security](docs/SECURITY.md) | What agents can reach, and the remaining risk |

To build on it or change it: [Extending](docs/EXTENDING.md), [API](docs/API.md), [Agent CLI](docs/AGENT_CLI.md), [Architecture](docs/ARCHITECTURE.md), [State](docs/STATE.md), [Evaluation](docs/EVALS.md), [Benchmarks](docs/BENCHMARKS.md), [Contributing](docs/CONTRIBUTING.md) and the [Changelog](CHANGELOG.md).

[MIT license](LICENCE).
