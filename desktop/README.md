# GoWorkerAI desktop preview

The Wails desktop app shows and controls the real daemon through the public [`client`](../client/README.md) package. Submit work from the active configuration, watch the live transcript, review pending approvals, and copy the checkout command when a task delivers a branch. The hub shows the daemon’s dispatch state and FIFO queue; the Cockpit shows the Dispatch panel only while the hub is paused, and **Pause all** in the header pauses it. You can approve with the full subject hash, reject with a reason, cancel a task, or resume the hub.

## Language

The interface is in English by default, whatever the system language. Use the **EN | ES** switch in the header to change the whole interface to Spanish or back. The app applies the change at once and remembers it in the window's local storage (`goworker.lang`). Dates and numbers follow the selected language. Agent output, diffs, check output, and task inputs are shown as written and never translated. The language of agent replies comes from the manifest `language` setting, not from the switch.

To add or change interface text, edit the catalogs in `frontend/i18n.js`. Define each key in both `en` and `es`, keep one entry per line, and use `data-i18n` attributes for static text in `frontend/index.html`. A Go test fails when a key is missing in either language, when `app.js` or `index.html` uses an unknown key, or when `index.html` shows text that the catalog does not fill.

## Daemon connection

The app uses the default state directory: `GOWORKER_STATE_DIR` when set, otherwise `goworker` inside the user configuration directory (`~/Library/Application Support/goworker` on macOS, `~/.config/goworker` on Linux). To use another directory, set `GOWORKER_STATE_DIR` before launching the app.

At launch the app asks the daemon on `<state dir>/hub.sock` for its tasks. If nothing answers within one second, it starts `goworker --state-dir <dir> serve` in the background and waits up to 5 seconds for the socket. It looks for `goworker` next to the app executable first, then on `PATH`. The daemon keeps running when the app quits, and its output goes to `<state dir>/logs/daemon.log`.

To use a daemon on another machine, see [A daemon on another machine](../docs/REMOTE.md). In a directory that holds a forwarded socket or a copied token and no database, the app never starts a daemon.

If the daemon does not answer, the window says why in your language, and shows the command to run by hand:

```sh
goworker --state-dir <dir> serve
```

## Run it

From the repository root, `scripts/start.sh` checks the requirements, builds the app and the `goworker` CLI into `dist/`, and opens the window. The next sections do the same by hand.

## Run on macOS

Install Go 1.27 or later and the Xcode Command Line Tools. From the repository root, run:

```sh
cd desktop
go run -tags production .
```

To build a standalone development executable:

```sh
go build -tags production -o /tmp/goworkerai-desktop .
/tmp/goworkerai-desktop
```

CI builds with macOS 13 as the deployment target. To match it and silence linker warnings about mismatched deployment versions locally, set these before building:

```sh
export MACOSX_DEPLOYMENT_TARGET=13.0
export CGO_CFLAGS=-mmacosx-version-min=13.0
export CGO_LDFLAGS=-mmacosx-version-min=13.0
```

### Application bundle

[Notifications](#notifications) need an application bundle. From the repository root, run:

```sh
desktop/package-macos.sh
open dist/macos/GoWorkerAI.app
```

The script builds `GoWorkerAI.app` with the `goworker` CLI inside, signs it ad hoc, and checks the result. It writes to `dist/macos`, or to the directory you pass as its argument, and replaces the bundle from an earlier run. It builds for the architecture of your Go toolchain. `VERSION` sets the bundle version (default: the latest `v*` tag, or `0.0.0`), and `CODESIGN_IDENTITY` signs with a certificate from your keychain instead. The bundle has no custom icon yet.

The bundle is not notarized: a copy that was downloaded or sent from another Mac is blocked by Gatekeeper on first launch until you allow it in **System Settings > Privacy & Security** (**Open Anyway**) or run `xattr -dr com.apple.quarantine /path/to/GoWorkerAI.app`.

Opened from Finder or the Dock, an app gets the system's short `PATH`. The daemon it starts uses the `PATH` of your login shell instead, so it finds the same agent CLIs as your terminal. If your shell does not answer within three seconds, the daemon keeps the short one.

## Run on Linux

The app runs on Linux with GTK 4 and WebKitGTK 6.0. Install Go 1.27 or later, a C compiler, and the development packages. On Ubuntu 24.04 or Debian 13:

```sh
sudo apt install build-essential pkg-config libgtk-4-dev libwebkitgtk-6.0-dev
```

On Fedora:

```sh
sudo dnf install gcc pkgconf-pkg-config gtk4-devel webkitgtk6.0-devel
```

Then build and run it the same way as on macOS:

```sh
cd desktop
go build -tags production -o goworkerai-desktop .
./goworkerai-desktop
```

Put the `goworker` binary beside `goworkerai-desktop` or on your `PATH` so the app can start the daemon. The default state directory on Linux is `~/.config/goworker`. The Antigravity adapter requires macOS, so on Linux its provider card reads **Not installed**; Codex, Claude Code, and the simulated agent work as on macOS.

This module pins Wails v3.1.0. Go embeds the browser assets at build time. The build requires no Wails CLI, Node.js, or running daemon. The module depends on the root module through a local `replace` directive.

Select a task with a pointer, or use Tab and Enter. The Up and Down arrows move through tasks when a task button has focus, and Home and End select the first and last tasks. The transcript follows the newest output until you scroll up. The window has four tabs: **Cockpit** (overview), **Work**, **Team**, and **Flows** (**Cabina**, **Trabajo**, **Equipo**, and **Flujos** in Spanish). Cockpit lists what needs you, read from the daemon's inbox like `goworker inbox`, with each item's reason, an **Open** button, and the buttons that resolve it: an approval offers Approve, Request changes, and Reject, which open the Work approval card and ask for the confirmation there; a paused task offers Repin, Resume, or Cancel as the daemon suggests; and what only the CLI can do offers **Copy command** (more than three alerts of one kind collapse into one line that leads to Work), the instrument cards, and the timeline; panels without data stay hidden. Click a Tokens card to open the usage panel with the last 7 days per day, per member, and per workflow. Work has a **List | Board** switch (**Lista | Tablero**) that the app remembers. The board shows every task in five columns, Queued, Working, Waiting for you, Done, and Needs a look, with the same counts as the Cockpit; it has no dragging, and a card opens the task in the list. A task without a summary is named by the first line of its brief, issue, or first text input. Work is the workbench: the Completed group shows the newest finished tasks, and **Load older** (**Cargar anteriores**) at its end adds the next page of older ones; tasks you loaded stay in the list while the app is open. The inbox lists waiting approvals (oldest first, with their age), open failures, running and queued tasks, and completed tasks. Tasks that a coordinator launched appear under the task that launched them, with a count such as "1 of 2 subtasks done" and a button to fold them away; a subtask listed in another group says which task launched it. Task detail lists **What it launched** with each subtask's status, and a subtask links back to its parent under **Launched by**. When a task waits for approval, a sticky decision panel at the top names the step and member, shows the check status, and offers Approve, Request changes, and Reject (shortcuts A, C, and R; every decision asks for confirmation, and reject and request changes need a written reason inline). After a decision the view jumps to the next pending approval. A failure shows a one-line reason and the last 20 log lines, with the full log behind **Show log**. Use New task to open the submission dialog: with a coordinator flow in the configuration it opens in **Ask the team** (one brief and a project), and **Advanced** shows the explicit workflow and inputs. The gear in the header opens the settings drawer with the daemon connection, the configuration revision (short hash with copy), the language switch, and **Resume hub** when the hub is paused. Team shows and edits the roster; each card says what the member does now (working on a task and its step, waiting for your review, paused until a time, tasks waiting for it, or free), with a shape as well as a color, and a click opens that task in Work. Flows builds and publishes workflows visually; each workflow card has a **When it starts** block that lists starting by hand and every trigger for that workflow, with its state (paused, next check, last error, or last event) and **Pause**, **Resume**, and, for a trigger with `source: fire`, **Run now**. Triggers are defined in the configuration; the app does not edit them. A task started by an agent, a retry, or a trigger says so in Work, and task detail shows its **Origin**. Task detail shows workflow progress, task inputs, and available event times in local time; hover over a timestamp for UTC. Approval changes use a colored diff with text markers. **Audit report**, collapsed until you open it, loads the task's report: totals, checks with failed packages and tests, repairs, reviews with their feedback, notes left out of scope, step results, and, for a coordinator, the totals with the tasks it launched and a link to each. It says when the daemon cut the report to fit its size limit. Technical details, including the approval subject and event timeline, start collapsed. A failed check stops the task before approval and its recorded output appears in the task detail.

## Autonomy

The Cockpit says why a task did or did not ask for you. **Needs you** names the reason for each approval: the rails block it (approving needs a written reason), the reviewer asked for a person, or the facts the risk gate listed. It also lists a paused autonomy and tasks paused on a spent budget, with when they resume on their own. **Started in the last N h** (the timeline's time window) counts what started by you, by each trigger, by the coordinator of each parent task, and by other agents, with the latest tasks of each. **Autonomy log** lists the last 100 automatic decisions, newest first: automatic approvals and change requests with the judge's verdict and the rail facts, approvals over a block, review rounds, coordinator wakes, triggers that started, skipped, or failed, spent budgets, blocked admissions, and autonomy pauses. While autonomy is paused the header shows **Autonomy paused**, with who and why on hover; it is separate from **Pause all**.

## Notifications

While the app is running, even with its window hidden or minimized, it shows a system notification when a task needs an approval, fails or is interrupted, or pauses (with the reason), and when a coordinator task that launched subtasks succeeds. Clicking one brings the window forward with that task open in Work. Events from before the app started are never announced, and each task announces each kind once until it runs again. The settings drawer has one switch per kind, all on by default, remembered in the window's local storage (`goworker.notify`); the text follows the interface language.

On macOS, the Dock icon's badge counts the items of the daemon's inbox, the same source as **Needs you**, and clears at zero.

On macOS, notifications need an application bundle with an identifier and your permission, which the app asks for when the first one is due. Run with `go run` or as a bare executable, the app logs that they are unavailable and works without them. Closing the last window quits the app on macOS, which ends notifications. On Linux notifications need a desktop notification service on D-Bus, and there is no badge.

## First run

When no active configuration is published (`GET /config` returns `null`), the window shows a two-step card:

1. **Your project.** Choose the folder with the system dialog or type its full path. It must be in a Git repository with at least one commit; a subfolder resolves to the repository root. The app fills in the test command it detects (`go.mod`, `package.json`, `pyproject.toml`, `pytest.ini`, or `Cargo.toml`, like `goworker init`), which you can change or clear. A command that needs a shell, such as one with `&&` or quotes, runs through `sh -c`. The project name is under **Advanced**.
2. **Your team.** Codex, Claude Code, and Antigravity are listed as ready, installed but signed out (with the sign-in command), or not installed; **Check again** repeats the check. A CLI whose sign-in cannot be checked counts as usable. The proposed team is an implementer (edits files and runs commands) on the first ready provider, a read-only reviewer on a second one or on the same one, and a read-only coordinator with the reviewer. You can change each, including to the simulated agent, which changes nothing and is the default when no CLI is usable. Antigravity is not offered as coordinator, because without write access it runs no commands and so cannot launch tasks.

**Start** publishes with `expected: "none"`: the project, one profile and team member per role (without a model, so each CLI uses its default), the `task.submit` hub tool limited to `implement` and three tasks, and two workflows. It then opens **New task** on `implement`.

- `implement` runs the implementer, the test command (with up to two repair attempts, and no check step when there is no command), the reviewer (which can send the work back for two rounds), and an approval under the default risk policy. Without a test command every task waits for your approval.
- `big-goal` (shown as **Split a big goal**) has the coordinator turn a goal into `implement` tasks and [wake](../docs/CONFIGURATION.md#coordinator-wakes) as they report until the goal is done. It approves nothing and has no approval step of its own. It is left out when the coordinator is the simulated agent, which launches nothing. Later, **New task** opens in **Ask the team**, which sends to this workflow; **Advanced** chooses `implement`.

## Team

The **Team** tab displays the roster as member cards showing each member's name, role, provider badge, plain-language permissions, and 7-day token usage, followed by **+ Add member**.

Click **Edit** on a card or **+ Add member** to open the right-side drawer. From the drawer you can set a new member's name, update the role, responsibility, provider, workspace permissions, internet access, and instructions, or expand **Advanced options** for model, timeout, isolation, max turns, tools, MCP grants, and skills. Saving publishes the full configuration against the loaded revision:

- Changes that alter execution authority open a confirmation modal with the daemon's reported authority changes before publishing.
- Concurrent configuration updates show a reload prompt so you can refresh before saving again.
- Validation errors appear next to the matching field when available, or at the top of the drawer.

## Workflows

The **Flows** tab (**Flujos** in Spanish) lists active workflows as cards with each workflow's name, allowed projects, step count, and color-coded mini step pills (`Agent`, `Check`, `Your review`), plus **+ New workflow**.

Starting a new workflow opens a template picker with **Fix a problem**, **Write tests**, **Code review only** (preferring a read-only member or profile), and **Blank**, pre-selecting the first available project and team member/profile. The visual builder drawer edits projects, task inputs (`Text`, `Choice`, `Yes / No`, `Number`, with `max_bytes` under **Advanced**), and an ordered list of step cards with **↑**, **↓**, and **Remove**:

- **Agent** — selector with two groups, the team's roles (each with how many members have it) and specific members or profiles, and step instructions. A step has a role or a member, never both: choosing one removes the other. A role that no member has stays selectable as the current value and is flagged. Moving a step from a role to a member also removes its cross-provider review setting, which only works with a role, and a hint says so. Pills in the workflow list show the role name when the step has no profile. Step settings the editor does not show (`rework`, `revise`, `judge`, `wake`, `check`) are kept when you save. **Advanced** has controls for `from` context steps, typed `output` fields, `max_fix_attempts`, and `fresh_session`.
- **Check** — runs the selected project's configured check command.
- **Your review** — selects which earlier steps are reviewed (defaulting to all earlier agent steps when added), plus **Advanced** `max_revisions`.

Click **View YAML** to open a read-only, copyable YAML preview generated from the current edits, or **Publish** to validate and publish with revision checks, authority confirmation, conflict reload, and inline field error mapping.

## Fake smoke from the app

1. Prepare a Git repository and the fake manifest from steps 1 and 2 of the [fake smoke quickstart](../README.md#quickstart-fake-smoke). Use the sample check that writes `smoke-result.txt`. Publish the manifest once with `goworker config apply` against the daemon’s state directory.
2. Launch the desktop app against that state directory. Click **+ New task**, choose the `fix-issue` workflow and the project, enter `Smoke test.` as the issue, and click **Submit task**. **Advanced options** holds the generated request ID; keep it to retry the same request.
3. Watch the fake output in **Agent activity**. When the task is awaiting approval, open it from **Needs you** and review `smoke-result.txt`, the check result, and the full subject hash. Click **Approve**.
4. The task reaches **Succeeded** and shows its task branch. Click **Copy checkout command** to put the command on the clipboard, or **Deliver to BRANCH** to merge the work into the branch it started from. When that branch is protected, the confirmation says so, and **Deliver** stays disabled until you type the branch name.

After the configuration is published, the app handles submission, monitoring, and approval. The daemon can run in the background or in its own terminal.

## Webview routes

Wails handles these routes inside its webview asset handler. The backend reads everything it shows of a task, diffs and logs included, through the daemon’s Unix socket.

- `POST /project/choose` opens the native folder dialog and returns `{path}`, empty when cancelled.
- `POST /project/inspect` (`{path}`) returns `{root, name, subfolder, check: {argv, detected}}` for the Git repository containing an absolute path, or a `PROJECT_*` error code.
- `GET /providers` returns the daemon’s [provider report](../docs/API.md#provider-connections); `?refresh=1` repeats the connection checks.
- `GET /snapshot.json` returns tasks, pending approvals, hub status, and workflow input schemas. Tasks are the unfinished ones and the newest finished ones, with clipped inputs, and `next` names the oldest finished task when older ones remain. `GET /tasks?before=TASK` returns the next page of older finished tasks in the same shape.
- `GET /api/feed?after=SEQ` returns audit events after the given sequence. A single background loop reads the daemon feed with a 25-second wait and resumes from the last received sequence after a disconnect. It retries after 1 second, doubling up to 10 seconds. Older cursors can replay from the durable feed. Transcript observations update the view directly, and task, approval, hub, or configuration changes refresh the snapshot.
- `POST /notifications/settings` (`{lang, approval, failure, pause, mission}`) tells the backend which notifications to show and in which language.
- `POST /tasks` submits `{workflow, project, inputs, key?}`.
- `GET /tasks/{id}` and `GET /tasks/{id}/events` return one task with its full inputs, and its events.
- `GET /inbox`, `GET /team` and `GET /usage?days=N` return the daemon's inbox, the roster with what each member does now, and the [usage](../docs/API.md#usage) of the last days.
- `POST /config` publishes the configuration that the team and flow editors changed.
- `GET /approvals/{id}` returns the approval and review detail.
- `GET /tasks/{id}/check` returns the recorded failure output when available.
- `GET /tasks/{id}/work` returns the last change that the task stored, by file, and what its first agent said about it.
- `GET /tasks/{id}/report` returns the daemon's [task report](../docs/API.md#task-report) unchanged.
- `POST /tasks/{id}/copy-checkout` copies the delivered branch’s checkout command to the system clipboard.
- `POST /tasks/{id}/deliver` (`{into?, method?, keep_branch?, dry_run?, confirm_protected?}`) delivers the work into a local branch.
- `POST /approvals/{id}` (`{approve, hash, reason?}`)
- `POST /approvals/{id}/request-changes` (`{hash, feedback}`)
- `POST /tasks/{id}/repin` moves a held task to the active configuration.
- `GET /tasks/{id}/recovery` and `POST /tasks/{id}/recovery/{action}` inspect and reconcile an interrupted task.
- `POST /tasks/{id}/cancel` (`?tree=true` cancels the tasks it launched too)
- `POST /pause` (`?reason=`)
- `POST /resume`
- `POST /tasks/{id}/retry` submits the work of an ended task again; asking twice returns the same new task
- `POST /tasks/{id}/handle` (`{"note"}`, 1 to 500 bytes) marks a failed, cancelled or interrupted task handled, or dismisses a failed delivery
- `POST /autonomy/pause` (`?reason=`, up to 200 bytes) and `POST /autonomy/resume`
- `GET /triggers` lists the configured triggers with their state and recent events.
- `POST /triggers/{id}/pause` and `POST /triggers/{id}/resume` pause or resume a trigger.
- `POST /triggers/{id}/fire` runs a `source: fire` trigger once with a new request ID and returns the admitted task.

Task, event, and approval shapes follow the [control socket API](../docs/API.md). Daemon error codes reach the window unchanged; while the daemon does not answer, the code is `DAEMON_UNAVAILABLE`, `DAEMON_START_FAILED`, `DAEMON_NOT_FOUND`, or `DAEMON_REMOTE`, with the `command` that starts it and its `log` when they help.

## Verify

Run the [coverage checks](../docs/CONTRIBUTING.md#verification) from `desktop/`. For webview or asset changes, also [run the production preview on macOS](#run-on-macos) and exercise the affected views.

The desktop configuration endpoint reads the active manifest and publishes updates using revision checks. Authority changes require explicit confirmation.
