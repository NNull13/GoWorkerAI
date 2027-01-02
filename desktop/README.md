# GoWorkerAI window

The window shows and controls the daemon. It has no state of its own: what you do here, the `goworker` command does too.

## Install it

The [README](../README.md#install) has the downloads. Each one brings the window and the `goworker` command:

| Download | Where `goworker` is |
| --- | --- |
| Mac | `/Applications/GoWorkerAI.app/Contents/MacOS/goworker` |
| `.deb` | On your `PATH` |
| AppImage | `bin/goworker` in the [state directory](#the-daemon-behind-it), after you open the window once |

- **Update.** When no task is running, run `goworker stop`, install the new version over the old one and open it. Without the stop, the daemon of the old version goes on. If you use `goworker service install`, run it again instead.
- **Mac.** The app is not notarized. The first time, allow it in **System Settings > Privacy & Security**, or run `xattr -dr com.apple.quarantine /Applications/GoWorkerAI.app`.
- **AppImage.** It brings WebKit and GTK with it and takes the graphics, the fonts, `bubblewrap` and `xdg-dbus-proxy` from the system. It needs glibc 2.39 or later. On Ubuntu and Debian use the `.deb`: recent versions of Ubuntu do not let an AppImage start the sandbox of WebKit, and the window says so.
- **`.deb`.** It installs an AppArmor profile that lets the window start that sandbox.

## Run it from source

From the repository root:

```sh
scripts/start.sh
```

The script checks what is missing, builds the window and the `goworker` command into `dist/`, and opens the window. You need Go 1.27 or later, Git and:

| System | Also |
| --- | --- |
| macOS 13 or later | `xcode-select --install` |
| Ubuntu 24.04, Debian 13 | `sudo apt install build-essential pkg-config libgtk-4-dev libwebkitgtk-6.0-dev` |
| Fedora | `sudo dnf install gcc pkgconf-pkg-config gtk4-devel webkitgtk6.0-devel` |

## The daemon behind it

The window uses the state directory in `GOWORKER_STATE_DIR`, or the default one. The default is `~/Library/Application Support/goworker` on macOS and `~/.config/goworker` on Linux.

If no daemon answers there, the window starts one. It uses the `goworker` beside it, or else the one on your `PATH`. From an AppImage, or from a Mac app that is not in Applications yet, it first copies that `goworker` to `bin` in the state directory, because the original goes away with the window. That daemon goes on working when you close the window. It writes to `logs/daemon.log` in the state directory. `goworker stop` stops it when no task is running.

The window starts the daemon with the `PATH` of your login shell, so the daemon finds the same agent CLIs as your terminal. This matters most when you open the window from Finder.

If the daemon does not answer, the window says why, shows the command to run, and keeps the last known state on the page until it connects again. The window never starts a daemon in a directory that holds a forwarded socket or a copy of the token but no `state.sqlite`. That is the directory of a daemon on another machine. See [Remote](../docs/REMOTE.md).

## First run

With no configuration published, choose one or more folders inside Git repositories with at least one commit. Review the detected commands for installing dependencies and running tests. Choose **Continue without a project** if you do not have a repository yet. Then choose how to start.

- **Sample team** starts with a coordinator, implementer, designer and reviewer. The window prefers installed providers with a confirmed sign-in, then installed providers whose sign-in could not be checked. For a tool that is missing or signed out, it shows the command to paste in the terminal; then choose **Check again**. If no tool is ready, you can try the simulated agent, which leaves your files untouched. Change the members or providers before you start. Keep `implement` and choose which other workflows to include. The choices include Design, Review a pull request, Write tests, Split a task when there is a reviewer to divide it, and Split a big goal when the coordinator can launch tasks. Tests run only in projects with a test command. Approvals expire after 24 hours.
- **Empty** opens **Team** with any projects you selected. Add members, workflows and projects in any order. A new implementer, designer or reviewer can bring the workflow of its role, and **New workflow** in **Workflows** starts from a template, which includes a check step only when a project has a test command. While nobody on the team can launch tasks, **New task** goes straight to a workflow. If the team has a coordinator, the editor of a workflow that ends with your approval then shows **Let NAME launch this workflow**, ticked. Leave it ticked and the same publication lets the coordinator launch it, after you confirm the new permission. Untick it and nothing is granted. Once the team launches tasks, every workflow that its coordinator can launch shows the box: ticked when it is allowed already, and unticked when it is not. Tick it or untick it and publish to change that. The box is not there when the coordinator does a step of that workflow.

**Choose folders…** opens the dialog of the system. Where there is none, as when the page is open in a browser, the page lists the folders of the computer where GoWorkerAI runs, starting at the home folder of its user. Tick the Git repositories to use. Hidden folders are not listed; type their path.

**Clone from a URL…** is for a repository that is not on that computer yet. Give its HTTPS or SSH address and the folder to keep it inside, and it joins the list when it is there. **Cancel** stops it and leaves nothing behind.

- A private repository needs Git to have access to it already, on the computer where GoWorkerAI runs and without questions: a credential helper for HTTPS, or a key without a passphrase or in an agent for SSH. GoWorkerAI creates no keys and asks for none. It refuses an address with a password in it, because Git would save it where agents can read it.
- The first SSH connection to a server accepts its identity and keeps it in `known_hosts`. If it changes later, nothing is cloned. A `core.sshCommand` or `GIT_SSH_COMMAND` of yours is used as it is.
- Submodules are not cloned. A clone stops after 30 minutes.

If you started without a project, use **Connect a project** in Team, Workflows, Cockpit, or New task. The first project is attached to every workflow in the same publication and the window uses the setup and test commands you selected.

## The tabs

- **Cockpit** shows what needs your decision, who is working, whether providers can keep going, and what happened. See [The Cockpit](#the-cockpit).
- **Tasks** is a board of four columns: pending, in progress, waiting for you and finished. Each card shows the state and its age, one mark for each step, and who works on it or why it waits. The title opens its task. When pending tasks wait because others take every place of their project, a line above the board says so and links to those tasks, first the ones that wait for your approval. Drag a card to another column, or choose **⋯** or press M on it, to do what that move means: deliver, approve, ask for changes, retry or mark as handled. A column that cannot take the card says why, and what needs your answer asks before anything is sent. Only the menu cancels or rejects. Finished shows the five newest until you choose **Show all**. Below the board, **Timeline** shows what each task did over 6 hours, 24 hours or 7 days, drawn only from the events that the window has; it says when some history is missing. A task reads from top to bottom: your decision, what changed file by file, how it went round by round, and the words of the agent. Approval evidence paths are under **Request and technical details**. At an approval you can **Approve**, **Request changes** or **Reject** (keys A, C and R); each asks for confirmation. A finished task offers **Deliver to BRANCH** and **Copy checkout command**. Open **Audit report** to see each action’s outcome, who decided, the destination and redacted input for each recorded attempt, and the latest output preview.
- **Team** shows a card for each member: who it is, what it does now, its first-try rate or its reviews, its provider and its permissions. Members with work that waits for you come first. The heading adds members. Select a working member’s status to open the task, or select available results to see past work. **Edit** changes the provider, access, model, tools, skills and instructions. **Compare** puts two models or two members side by side.
  In the member editor, open **Advanced** to choose a model for a single provider
  or add up to four models in preference order. With several providers, choose
  one model for each provider in the provider order. The selector shows names
  and IDs from the installed provider CLI. When a provider has a single model
  field, **Let the agent choose** appears first. To use the provider default
  from an ordered list, remove rows until one remains, then select that option.
  A saved ID missing from the catalog remains selected and is marked unavailable.
  If the list cannot be read, the editor explains why and lets you enter an ID
  by hand. Clearing the only model field uses the provider default. Blank rows
  in an ordered list are skipped when you save. You can save while discovery
  is unavailable. **Refresh models** reads the provider again.
  **Effort**, next to the model, sets how hard the model thinks. It offers only
  the efforts that the catalog lists for every model of the member, or all of
  them when the catalog does not say. If you change the model or the effort to
  a pair that the catalog rules out, choose another effort before you save. A
  pair that was already saved stays while you edit the rest. **Let the agent
  choose** names the default of the model when the catalog gives it.

- **Providers** shows quota windows and recorded tokens for today, 7 days or 30 days. Open a provider's model table for runs, new and cached input, output, share of reported tokens, and any cost the provider reported. The daily chart and **Not used by the team** start closed. **Read now** refreshes the limits through the provider CLIs without starting an agent or using tokens. Quota percentages include use outside GoWorkerAI.
- **Workflows** shows a card for each workflow, with its steps drawn and what starts it. Run it from its card, or choose **Edit**, its name or its drawing to open its graph. Drag a step from the bar to the line where it goes, and choose a step to see its settings. Add triggers with **+ Trigger** in the graph of the workflow. A workflow can have several triggers, including a schedule, commits on a branch, a pull request, a labelled GitHub issue, an email, or a request from another program: [Connect a trigger](../docs/TRIGGERS.md) goes step by step. The **Triggers** overview below the cards shows status and history, lets you pause or resume a trigger, and opens its workflow for editing. **+ Action** ends it, or goes on, with something that happens: see [Actions](#actions). **+ Decision** splits a workflow into paths, each with its rules and steps. **+ Send to a workflow** starts tasks of another workflow, and **+ At the same time** works on several parts at once. **What it is for** says what the workflow does, and each input can say what to write in it: people read both in **New task**, and other agents use them to choose a workflow. Under **More options**, **Ask when something is missing** lets an agent stop and ask you; the task shows the question with a box for the answer. **View YAML** shows the result.
- **Tools** shows each tool's status, what it does and where it is used. Open a row to edit it, or choose **New tool** to write code in Go or Python or connect a service such as mail, a webhook, GitHub or an MCP server. The list names workflows that use a tool in a tool step or an action, including inside decision paths and parallel branches. The window also lists those workflows when they prevent you from deleting, removing, turning off, or renaming a tool. Only drafts have editable names.

### The Cockpit

- **To decide** shows up to five rows for approvals, failures and work ready to deliver. An approval shows why it needs you, its wait time and the reviewer when known, plus file and line counts when the window already has them. Failed checks name the tests when the output includes their names. For other check failures, the window shows the first diagnostic it finds in the recorded output, such as `./greet.go:7:6: Bye redeclared in this block`. The task page shows the diagnostic above the check log, including when the check failure is outside the task’s scope. Work ready to deliver shares one row, which opens the task, or Tasks when there are several. The bell also holds postponed and dismissed notices. See [Notifications](#notifications).
- **Crew** shows up to six tasks at work or paused, one row each. Select the task to open it or the member to find them in Team. The pending count opens the pending group in Tasks, which also offers usage by member and workflow. Free members share a row of chips.
- **Providers** shows the team's providers, the most limited first, with their tightest quota window and today's recorded tokens. Select a provider for its full reading. When a provider runs out, the card names the members known to stop.
- **Flight log**, below the crew, starts open with the last 6 hours selected. It shows who is working now, followed by the latest outcome for each task in the window's history. Choose 1, 6 or 24 hours. Expand an older time range to see its tasks. When the selected period is quiet, the log shows the last known outcome if available.

Select the **Free**, **Providers**, or **Flight log** heading to hide that section. The window remembers the choice on this computer. The collapsed flight log keeps its period summary visible, and a collapsed provider section still shows an exhausted provider. When the disk is running out of room, a line at the top says how much is left and whether new tasks still start.

If the daemon stops answering, the Cockpit goes grey and says since when it shows the last known state.

### Renaming and deleting a workflow

Change **Workflow name** in the editor and publish. The steps that send work to it, its triggers, the triggers that wait for it and the permission to launch it follow the new name. Finished tasks keep the old one.

**Delete workflow**, at the bottom of the editor, asks first and lists what goes with it: its triggers, the triggers that wait for it and the permission to launch it. While a step of another workflow sends work to it, it cannot be deleted, and the window says which one.

A task that is not finished cannot go on after its workflow is renamed or deleted: it stops at its next step, or when you approve it. The window says how many there are. Finish them first.

### Actions

**+ Action** adds a step that merges the work, opens a pull request, takes one out of draft, or uses one of your tools, such as a mail or a webhook.

1. Choose the action. For a pull request the computer needs the `gh` command, signed in, and the workflow needs permission to push; the step says so when it lacks it. Its **branch** is the name that the work gets in the remote, such as `fix/login`; without it, the remote gets the internal name of the task branch.
2. Say what it receives: data of the task, the answer of a step, or a value that you write.
3. Under **Ask me first**, choose every time, only when a rule is met, or never.
4. Choose what happens when it fails: ask you what to do, or go on.

Tasks that only run actions and never produce file changes skip the **What changed** section.

When it asks, the page of the task shows the action, its data, which you can correct and a phone shows in full, what it changes, what is already done and what follows. The button says what it does, such as **Merge**. **Go on without it** leaves it out. To change a protected branch, type its name. When an action fails, only that one asks again. When nobody knows whether it happened, you can also answer that it did.

When you retry an action, the page keeps the last values it tried, including your corrections. You can edit those values again before approving. If the workflow's source data or the action's target changes before the retry runs, the page asks you to review the updated proposal.

### Sending work to another workflow

**+ Send to a workflow** adds a step that starts tasks of another workflow. The template **Split a task** has one ready.

1. Choose the workflow that gets the work. One that cannot get it is disabled and says why, such as a workflow whose work would come back to this one.
2. Choose one task, or one task for each item of a list that an earlier agent answers. When there is no list, **Ask an agent for a list** adds that agent before the step. In the answers of an agent, a **List** has its most items, up to 50, and what each item holds.
3. Say what each task receives. Data with the same name goes by itself.

Under **More options**, the task can go on without waiting, a failed task can stop it or not, and the work can go to another project. The types of the data must be the same. A value that may be missing cannot fill something that the other workflow always needs: tick **Always** next to the part of the list or the answer of the agent, or make the data of the task required. When a text can be longer than the other workflow takes, or a value may not be one of its choices, the editor says so next to the field and you can still publish. If one like that arrives, the step fails.

The page of the task shows what each step sent, how each task goes, who works on it, and how many it still waits for. A task whose member is busy says who it waits for. A task that another one sent links to it. Cancelling a task also stops the tasks it waits for, and the window lists them before you confirm.

### Working on several parts at the same time

**+ At the same time** adds a step with two to eight branches. Each branch has its own steps and works in its own copy of the project, and their changes come together before the next step. The template **Review from several angles** has one ready: three agents look at a pull request for correctness, security and tests, one sums up what they found, and you approve.

1. Give each branch a name and its steps, with **+ Add step** in the branch. A step in a branch can do what any other can, except start more branches. **+ Branch** adds one, and the menu of a branch renames, moves or deletes it. The graph draws the branches side by side, or one under another when they do not fit in the window at a size that can be read.
2. When a branch changes files, add your review in the branch or after them all. The editor says which branch lacks one, with a button that adds it.
3. Under **If a branch fails**, the task stops when the others end, or goes on without the changes of that branch.

A branch reads the data of the task, the steps that always run before the branches, and its own earlier steps, never another branch. The steps after the branches read the whole step, not one inside it.

When the team or the project takes one task at a time, the editor says that the branches will take turns and which setting of the configuration file to raise.

The page of the task shows each branch, who works on it, and how many it still waits for. A branch links to the task that it is part of. It has no delivery of its own, and starts again only with that task. Its page says where its changes are: when the task ends well they are part of it, and its own Git branch is deleted. Otherwise it stays. If two branches change the same part of a file, the task stops and says which ones and where the work of each one is: nothing is lost.

**Search or do**, or Cmd+K (Ctrl+K on Linux), finds a task, a workflow or a page by any of its words, and starts the usual actions. **?** shows every key.

**New task** sends work: with a coordinator, write a goal in **Ask the team**, or choose a workflow with **Pick a workflow**. Below its drawing, a line says how many agents it uses, whether you review the work, and the name of each action with when it normally asks you first. It marks what depends on the path that the task takes. **Pause all** in the header stops new work. The gear opens **Settings**. Connection status and the button to resume a paused hub are at the top. **Copy the guide for your agent** copies a page to paste in the chat of Claude Code, Codex or another agent, so that it uses the team for you. Choose your language, edit project commands, set notifications and automatic actions, or allow requests from other programs. Open **Connection details** to see the last update and configuration revision, or **Share your setup** to export or import a file.

A change that gives an agent more authority asks for confirmation before it is published. If somebody else published meanwhile, the window asks you to reload first.

**Language.** English by default; **EN | ES** in the settings switches it. What agents write, diffs and logs are never translated.

## Notifications

Press **I**, select the bell or choose **Notifications** in search from any tab. The bell and the Tasks tab count only decisions, including those you postponed. A dot without a number means there are notices and no decisions.

- **Later** brings the item back in one hour, four hours or tomorrow morning, within 24 hours. A changed item comes back sooner.
- **Dismiss** hides a notice only in this browser. Use **Undo** within ten seconds or **Show again** in History. Only ready work has **Dismiss all**. The Tasks board still shows the work.
- **Mark handled** saves a note for everyone and closes the item in the daemon’s inbox. Ready work stays on its branch. An interrupted task that holds its project still needs a recovery decision.
- When a failed task's partial work could not be saved, the recovery banner lets you keep it on a branch, retry, or discard it. Retry first saves the work, and starts nothing if it cannot. It is not offered for a parallel branch or a task that resolves a conflict. The project can keep running while you decide.
- If a delivery has conflicts, **Send back to the team** opens the task that will resolve them. The two tasks link to each other. You can also retry delivery from the original task.

History shows up to 50 recent dismissals and closures from the last seven days. It is local to the browser. Open **Full record** for the task itself. The window keeps an item visible when it lacks the event or approval details needed to recognize it.

While the window is open or minimized, it notifies when a task needs approval, fails, pauses, or finishes a goal. Each kind has a switch in the settings, and a click opens the task.

On macOS, they need the application bundle and your permission. On Linux, they need a desktop notification service.

## Build the installers

```sh
DMG=1 ARCHS="arm64 amd64" desktop/package-macos.sh    # on a Mac: dist/macos
desktop/package-linux.sh                              # on Linux: dist/linux
```

- `package-macos.sh` builds `GoWorkerAI.app`, signed ad hoc. Without `ARCHS` it is only for your architecture, and without `DMG=1` there is no disk image. `CODESIGN_IDENTITY` signs the app with a certificate from your keychain.
- `package-linux.sh` builds the `.deb` and the AppImage for the architecture and the glibc of that computer, and says what it needs.
- An optional argument names another output directory. `VERSION` sets the version. It must be `N`, `N.N` or `N.N.N`. The default is the latest `v*` tag, or `0.0.0`.

GitHub builds all of them for each version and installs each one on a clean system first. [Contributing](../docs/CONTRIBUTING.md#installers) says how to try them before a release.

## Development

The window is a [Wails](https://v3.wails.io) v3.2.0 application in a Go module of its own. The page is plain HTML, CSS and JavaScript in `frontend/`, embedded at build time: no Node.js and no Wails CLI. It talks to `internal/app`, which reaches the daemon through the public [`client`](../client/README.md) package.

```sh
cd desktop
go run -tags production .
go test ./...
```

- Text lives in `frontend/i18n.js`, one entry per line, with every key in `en` and `es`. A test fails on a missing or unknown key.
- The routes of the page are in `internal/app/handler.go`. Shapes and error codes are those of the [API](../docs/API.md), plus `DAEMON_UNAVAILABLE`, `DAEMON_START_FAILED`, `DAEMON_NOT_FOUND` and `DAEMON_REMOTE`.
- On macOS, set `MACOSX_DEPLOYMENT_TARGET=13.0` and `-mmacosx-version-min=13.0` in `CGO_CFLAGS` and `CGO_LDFLAGS`, as `scripts/start.sh` does, to silence the linker.
- Run the [checks](../docs/CONTRIBUTING.md#verification) from `desktop/`, and open the views you changed.
