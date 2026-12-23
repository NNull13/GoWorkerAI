# GoWorkerAI

GoWorkerAI is a local hub that runs coding agents (`Codex`, `Claude Code`, `Antigravity`, and a credential-free `fake` one) on tasks in your Git repositories, each task in its own copy of the repository. It is for a developer who wants to hand work to agents and still decide what lands: an agent writes, another reviews, your tests run, and anything risky or disputed waits for your approval with its diff. Low-risk work can approve itself, unless you ask to see everything (`policy: always`), and every decision is recorded. Model inference happens inside each provider's own CLI; GoWorkerAI does not call inference APIs itself.

## What it looks like

**Desktop app.** The window has a Cockpit that lists what needs you, a Work tab to submit tasks, follow the live transcript, and approve, request changes, or reject, a Team tab for the agents, and a Flows tab for workflows. See the [desktop guide](desktop/README.md).

**CLI.** The same daemon is driven from a terminal:

```sh
goworker submit fix-issue --project my-app --input request.json
goworker inbox
goworker approve TASK
goworker deliver TASK
```

[Operating GoWorkerAI](docs/OPERATING.md) takes a task from `submit` to `deliver` on one page. `goworker COMMAND -h` prints the usage of any command.

By default the daemon runs one task at a time, and a project has one unfinished task at a time. `max_slots` raises the first limit, a project's `max_parallel` the second, and a team member's `max_parallel` sets how many role steps that member runs at once. See [Configuration](docs/CONFIGURATION.md).

## Install

Status today: there is no published release, so no download exists yet, and there is no Homebrew formula. Build it from source, on macOS or Linux (amd64 and arm64), with [Go](https://go.dev/dl/) 1.27 or later. Windows is not supported.

- **The window and the command line.** This builds both and opens the window. It says what to install if something is missing.

  ```sh
  git clone --branch develop https://github.com/NNull13/GoWorkerAI.git
  cd GoWorkerAI
  scripts/start.sh
  ```

  Run `scripts/start.sh` again to open it another day. The binaries stay in `dist/`. The daemon goes on working when you close the window. `goworker stop` stops it; with tasks running it lists them and asks for `--force`.
- **Only the command line.** From the same checkout:

  ```sh
  go install ./cmd/goworker
  ```

  Go puts `goworker` in `$(go env GOPATH)/bin`. If your terminal does not find it, add that directory to your `PATH`.

  `go install github.com/NNull13/GoWorkerAI/v2/cmd/goworker@VERSION` works without a checkout once a `v2` release is tagged. Until then it fails for any version, `@develop` included, because Go finds no release of the module.
- **Releases.** A release workflow builds archives and `checksums.txt` for `v*` tags and creates a draft release for the maintainer to publish. After the first one is published, the [GitHub releases](https://github.com/NNull13/GoWorkerAI/releases) will have them. The binary is unsigned and not notarized, so macOS Gatekeeper quarantines a downloaded copy: run `xattr -d com.apple.quarantine goworker`. `goworker version` says which one you have.
- **Desktop app.** Releases will not include it: use `scripts/start.sh`, or build it by hand as the [desktop guide](desktop/README.md) describes. On macOS, `desktop/package-macos.sh` builds `GoWorkerAI.app` with the CLI inside. It is ad-hoc signed and not notarized; see [Application bundle](desktop/README.md#application-bundle).
- **Docker (Linux).** No image is published. Build it with `docker build -t goworker:local .`; see [Docker](docs/DOCKER.md). The image has the `fake` agent only.
- **Kubernetes (experimental).** One daemon as a single-replica StatefulSet; see [Kubernetes](docs/KUBERNETES.md).

The Codex and Claude Code adapters need those CLIs installed and signed in; `goworker doctor` checks them. The Antigravity adapter runs on macOS only.

## Your first task

You need a Git repository with at least one commit. The daemon gives each task its own Git repository with the files of that commit.

### With the desktop app

1. Run `scripts/start.sh` (see [Install](#install)).
2. On first run, choose your repository folder. The app detects its test command.
3. Confirm the proposed team, which uses the agent CLIs that are ready, and click **Start**.
4. In **New task**, describe the work and submit it.
5. When the task appears under **Needs you**, review the diff and the check result, and click **Approve**. Then use **Deliver to BRANCH** or **Copy checkout command**.

For a run without credentials, follow the [fake smoke flow from the app](desktop/README.md#fake-smoke-from-the-app).

### Quickstart: fake smoke

The same with the CLI, with no credentials and no agent CLI. Use a new state directory at a short absolute path in both terminals.

1. Generate a manifest. `init` finds the Git root, picks a check command, and writes `goworker.yaml` there with the `fix-issue`, `write-tests`, and `review-only` workflows on the `fake` profile. It prints the project ID, which is the directory name. See [Configuration](docs/CONFIGURATION.md#generated-manifest-goworker-init).

   ```sh
   export GOWORKER_STATE_DIR=/tmp/goworker-smoke
   goworker init --dir /path/to/repo
   goworker config validate /path/to/repo/goworker.yaml
   ```

2. For this smoke test, replace the project's `check` line in `goworker.yaml` with the following. The fake agent changes nothing, so the check creates a file for you to approve. Then create `request.json`.

   ```yaml
   check: {argv: ["/bin/sh", "-c", "echo 'Smoke test passed.' > smoke-result.txt"], timeout: 10m}
   ```

   ```sh
   echo '{"issue": "Smoke test."}' > request.json
   ```

3. In terminal 1, start the daemon. It creates the state directory.

   ```sh
   goworker serve
   ```

4. In terminal 2, with the same `export`, publish the manifest and submit. Replace `repo` with the project ID. The output holds the task ID.

   ```sh
   goworker config apply /path/to/repo/goworker.yaml --expect current
   goworker submit fix-issue --project repo --input request.json --key smoke-1
   ```

5. Wait for the approval, then see what `next` proposes. Approve the task (it asks y/N), watch it end, and look at the result on its branch.

   ```sh
   goworker wait TASK_ID --until attention
   goworker next
   goworker approve TASK_ID
   goworker watch TASK_ID
   git -C /path/to/repo switch goworker/TASK_ID
   ```

`watch` exits 0 when the task succeeds. To merge the branch into your own, run `goworker deliver TASK_ID`; into `main` or `master` it asks you to type the branch name. See [Delivery](docs/CONFIGURATION.md#delivery-into-a-branch). To use a real agent, uncomment the `codex` profile in the manifest and point the workflows at it. See the [example workflows](examples/README.md).

## What keeps your repository safe

- **Local and private.** The daemon listens on a Unix socket (mode 0600) in a private state directory (mode 0700), so only your OS user can connect. Agents run as child processes of that same user.
- **Operator token.** Every request that changes state needs the token the daemon writes at each start. Agents never receive it, only their own token for the `/agent/v1/` routes, revoked when the attempt ends.
- **Scoped tokens.** An external agent can get a token that submits and follows work but cannot approve, reject, deliver, or change the daemon.
- **Own repository per task.** An agent works in a separate Git repository without a remote. Nothing it does with Git there reaches yours; the daemon brings over only the files of a finished task, as one commit on a `goworker/` branch.
- **Git writes.** The daemon never pushes. It creates `goworker/` branches and moves another branch only when you deliver a task or a rule you wrote (`rails.git.integrate`) does. A protected branch needs its name repeated, and a delivery runs the project check first.
- **Limits.** None of this is a boundary against a hostile process of your own OS user: it can read the token. `isolation` supports only `none`, so keep profiles that run arbitrary commands to trusted, supervised work. See [Security](docs/SECURITY.md#residual-risk).

## Run as a service

```sh
goworker service install
goworker service status
goworker service uninstall
```

`install` starts the daemon in your user session (a launchd LaunchAgent on macOS, a systemd user service on Linux) and keeps it running after you close the terminal. Stop any foreground daemon on the same state directory first. Logs go to `logs/daemon.log` in the state directory. Pass `--state-dir DIR` before `service` to use another one.

The service keeps the `PATH` of the terminal that ran `install`, where it looks for the agent CLIs. Run `goworker service install` again after you upgrade `goworker` or change that `PATH`: it restarts the daemon with the new binary, which interrupts the running tasks, so do it when none is running.

On Linux a user service stops when your last session ends, SSH included, and does not start at boot until you log in. On a machine that should work without you, allow it once:

```sh
sudo loginctl enable-linger "$USER"
```

## Uninstall

Finish or cancel the open tasks first, so that nothing is left in your repositories but the branches of finished work. Then stop the daemon:

```sh
goworker service uninstall
goworker stop
```

Delete the state directory, with its history, logs and tokens: `~/Library/Application Support/goworker` on macOS, `~/.config/goworker` on Linux, or the one you chose. On macOS the window keeps its language and layout in `~/Library/WebKit/goworker-desktop` and `~/Library/Caches/goworker-desktop`. Then delete the `goworker` binary, or the checkout if you used `scripts/start.sh`.

In each project, `git branch --list 'goworker/*'` shows the work you did not merge, and `goworker.yaml` is the configuration that `goworker init` wrote. Both are yours to keep or delete.

## Exit codes

These are the exit codes of the built `goworker` binary.

| Code | Meaning |
| --- | --- |
| 0 | Operation accepted, or `watch` ended in `succeeded`. |
| 1 | Internal error. |
| 2 | Invalid usage, request, inputs, or configuration. |
| 3 | Task, approval, or active configuration missing. |
| 4 | Revision conflict, authority confirmation required, key conflict, invalid transition, stale approval evidence or policy, or no revisions left at an approval. |
| 5 | Daemon not available. |
| 6 | Not allowed (missing or stale operator token, an action a scoped token leaves to a person, unauthorized agent token, agent token on an operator route, or tool denied by policy). |
| 10 | `watch` ended in `failed`. |
| 11 | `watch` ended in `cancelled`. |
| 12 | `watch` ended in `interrupted`. |
| 13 | `watch` ended in `rejected`. |
| 14 | `wait` timed out before its condition held. |

## Where to read more

- [docs/OPERATING.md](docs/OPERATING.md): drive a task from submission to delivery, with approvals, pauses, and brakes.
- [docs/REMOTE.md](docs/REMOTE.md): run the daemon on another machine and use it through SSH.
- [docs/CONFIGURATION.md](docs/CONFIGURATION.md): manifest, profiles, teams, coordinator template, dispatch limits, delivery, budgets.
- [docs/SECURITY.md](docs/SECURITY.md): tokens, what agents receive, and residual risk.
- [docs/ARCHITECTURE.md](docs/ARCHITECTURE.md): design, invariants, state machine.
- [docs/API.md](docs/API.md): the control socket, usage, reports, and storage retention.
- [docs/SERVICE.md](docs/SERVICE.md): run the daemon on a Linux server: restarts, disk, upgrades, backup and moving.
- [docs/STATE.md](docs/STATE.md): durable state and recovery.
- [docs/EVALS.md](docs/EVALS.md): workflow evaluation.
- [desktop/README.md](desktop/README.md): the desktop app.
- [CHANGELOG.md](CHANGELOG.md): user-visible changes.
- [AGENTS.md](AGENTS.md) and [docs/CONTRIBUTING.md](docs/CONTRIBUTING.md): rules for agents and contributors.
