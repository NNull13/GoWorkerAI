# GoWorkerAI window

The window shows and controls the daemon. It has no state of its own: what you do here, the `goworker` command does too.

## Run it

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

If no daemon answers there, the window starts one. It uses the `goworker` beside it, or else the one on your `PATH`. That daemon goes on working when you close the window. It writes to `logs/daemon.log` in the state directory. `goworker stop` stops it when no task is running.

The window starts the daemon with the `PATH` of your login shell, so the daemon finds the same agent CLIs as your terminal. This matters most when you open the window from Finder.

If the daemon does not answer, the window says why, shows the command to run, and keeps the last known state on the page until it connects again. The window never starts a daemon in a directory that holds a forwarded socket or a copy of the token but no `state.sqlite`. That is the directory of a daemon on another machine. See [Remote](../docs/REMOTE.md).

## First run

With no configuration published, the window shows the way of every change on a map and asks for two things:

1. **Your project**: a folder inside a Git repository with at least one commit. It detects the test command, which you can change.
2. **Your team**: an implementer, a reviewer and a coordinator, proposed from the agent CLIs that are installed and signed in. Without any, it proposes the simulated agent, which changes nothing.

**Start** publishes the configuration. It has two workflows:

- `implement` does the work, runs the tests, has the work reviewed and asks for approval. It has a test step only when the window found a test command. The approval expires after 24 hours.
- **Split a big goal** has the coordinator divide a goal into `implement` tasks and follow them until it is done. The window leaves it out when the coordinator is the simulated agent, because that agent launches no tasks.

## The four tabs

- **Cockpit** lists what needs you, with the reason and one button that takes you to the decision, and then the finished work that is ready to deliver. Below are the figures of the team, the agents at work, a timeline, the **Automatic decisions** with their facts, and the providers: green works, amber needs you to sign in, red cannot work now.
- **Work** is a board of the tasks; the finished ones stay folded until you open them. A card opens its task, and **Back** returns to where you were. A task shows a map of its steps, its live transcript, diff, checks and report. At an approval you can **Approve**, **Request changes** or **Reject** (keys A, C and R); each asks for confirmation. A task that could not take a decision because a value is missing asks which path to follow, with a button for each one; the map shows where each would go. A finished task offers **Deliver to BRANCH** and **Copy checkout command**.
- **Team** shows what each member does now, and edits its provider, access, model, tools and instructions.
- **Flows** edits the workflows and publishes them. A map shows the steps and the paths of each one; in the editor, a click on the map opens that step. The line **Starts** opens what starts each one by itself, to add or change it: a schedule, the commits of a branch or a labelled GitHub issue. **+ Decision** splits a workflow into paths, each with its rules, its steps and what comes after them: the steps below, or the end of the task. A path can hold one more decision. **Try it** shows which path some values take, without running anything. **⋯** renames, moves, copies and deletes a path, and moves or copies a step to another one. **View YAML** shows the result.

**Search or do**, or Cmd+K (Ctrl+K on Linux), finds a task, a workflow or a page by any of its words, and starts the usual actions. **?** shows every key.

**New task** sends work: with a coordinator, write a goal in **Ask the team**, or choose a workflow with **Pick a flow**. **Pause all** in the header stops new work. The gear opens the settings: language, notifications, autonomy, connection.

A change that gives an agent more authority asks for confirmation before it is published. If somebody else published meanwhile, the window asks you to reload first.

**Language.** English by default; **EN | ES** in the settings switches it. What agents write, diffs and logs are never translated.

## Notifications

While the window is open or minimized, it notifies when a task needs approval, fails, pauses, or finishes a goal. Each kind has a switch in the settings, and a click opens the task.

On macOS, they need the application bundle and your permission. On Linux, they need a desktop notification service.

## Application bundle

```sh
desktop/package-macos.sh
open dist/macos/GoWorkerAI.app
```

This builds `GoWorkerAI.app` for your architecture, with the `goworker` command inside. The app is signed ad hoc and is not notarized. An optional argument names another output directory.

- On another Mac, Gatekeeper blocks the app until you allow it in **System Settings > Privacy & Security** or run `xattr -dr com.apple.quarantine GoWorkerAI.app`.
- `VERSION` sets the version. It must be `N`, `N.N` or `N.N.N`. The default is the latest `v*` tag, or `0.0.0`.
- `CODESIGN_IDENTITY` signs the app with a certificate from your keychain.

## Development

The window is a [Wails](https://v3.wails.io) v3.1.0 application in a Go module of its own. The page is plain HTML, CSS and JavaScript in `frontend/`, embedded at build time: no Node.js and no Wails CLI. It talks to `internal/app`, which reaches the daemon through the public [`client`](../client/README.md) package.

```sh
cd desktop
go run -tags production .
go test ./...
```

- Text lives in `frontend/i18n.js`, one entry per line, with every key in `en` and `es`. A test fails on a missing or unknown key.
- The routes of the page are in `internal/app/handler.go`. Shapes and error codes are those of the [API](../docs/API.md), plus `DAEMON_UNAVAILABLE`, `DAEMON_START_FAILED`, `DAEMON_NOT_FOUND` and `DAEMON_REMOTE`.
- On macOS, set `MACOSX_DEPLOYMENT_TARGET=13.0` and `-mmacosx-version-min=13.0` in `CGO_CFLAGS` and `CGO_LDFLAGS`, as `scripts/start.sh` does, to silence the linker.
- Run the [checks](../docs/CONTRIBUTING.md#verification) from `desktop/`, and open the views you changed.
