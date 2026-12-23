# GoWorkerAI

GoWorkerAI runs coding agents on your Git repositories and lets you decide what lands. You describe the work. An agent does it in its own copy of the repository, your tests run, another agent reviews, and you approve the diff.

It is a local daemon with a window and a command line. It drives the agent CLIs you already have (Claude Code, Codex and, on macOS, Antigravity) and calls no model API itself.

- **You decide.** Risky or disputed work waits for you with its diff. Low-risk work can approve itself; `policy: always` asks you every time.
- **It keeps its place.** The queue, the approvals and the logs survive a restart. A task cut by a crash waits for you to retry it.
- **It stays on your machine.** The daemon listens only on a private Unix socket and never pushes.

## Install

You need macOS or Linux (amd64 or arm64), Git 2.38 or later, and [Go](https://go.dev/dl/) 1.27 or later. There is no published release yet, so build it from source:

```sh
git clone --branch develop https://github.com/NNull13/GoWorkerAI.git
cd GoWorkerAI
scripts/start.sh
```

`start.sh` says what is missing, builds the window and the `goworker` command into `dist/`, and opens the window. Run it again to open the window another day.

For the command alone, run `go install ./cmd/goworker` in the checkout. Go puts it in `$(go env GOPATH)/bin`, which must be on your `PATH`.

## First task in the window

1. Choose your repository. It needs at least one commit.
2. Confirm the team that the window proposes from the agent CLIs you have signed in to, and click **Start**.
3. Describe the work in **New task**.
4. When it appears under **Needs you**, read the diff and the test result, and click **Approve**.
5. Click **Deliver to BRANCH** to merge it.

The daemon goes on working when you close the window; `goworker stop` stops it. See the [desktop guide](desktop/README.md).

## First task in the terminal

This uses a simulated agent that changes nothing, so it needs no credentials. In your repository, whose tests must pass:

```sh
goworker init                          # writes goworker.yaml
goworker service install               # or run goworker serve in another terminal
goworker config apply goworker.yaml
echo '{"issue": "Describe the bug."}' | goworker submit fix-issue --project PROJECT --input -
goworker wait TASK --until attention
goworker next                          # what needs you, and the command that resolves it
goworker approve TASK
```

`PROJECT` is the name that `init` prints, and `TASK` the ID that `submit` prints. For real work, `goworker init --template coordinator` writes a team for the agent CLIs it finds, and `goworker doctor` checks them. `goworker deliver TASK` merges the result into the branch the task started from.

[Operating GoWorkerAI](docs/OPERATING.md) covers the rest: following tasks, asking for changes, pauses and recovery. `goworker COMMAND --help` prints the arguments of a command.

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
- the `goworker` binary and the checkout.

In each project, `git branch --list 'goworker/*'` shows work you did not merge, and `goworker.yaml` is its configuration. Both are yours to keep or delete.

## Documentation

| Page | What it covers |
| --- | --- |
| [Operating](docs/OPERATING.md) | From submission to delivery, pauses, recovery, exit codes |
| [Configuration](docs/CONFIGURATION.md) | Every field of `goworker.yaml`: projects, teams, workflows, approvals, budgets, triggers |
| [Examples](examples/README.md) | Complete manifests to copy |
| [Desktop](desktop/README.md) | The window |
| [Security](docs/SECURITY.md) | Tokens, what agents receive, remaining risk |
| [API](docs/API.md) and [Agent CLI](docs/AGENT_CLI.md) | The control socket, and what an agent can call |
| [Architecture](docs/ARCHITECTURE.md) and [State](docs/STATE.md) | Design, invariants, storage |
| [Evaluation](docs/EVALS.md) | Measuring workflows |
| [Contributing](docs/CONTRIBUTING.md) | Setup, checks, rules |
| [Changelog](CHANGELOG.md) | What changed |

[MIT license](LICENCE).
