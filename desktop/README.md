# GoWorkerAI desktop preview

The Wails desktop app shows and controls the real daemon through the public [`client`](../client/README.md) package. It lists the FIFO queue, event history, pending approvals (with expanded subject details and the full `subject_hash`), and hub state, and it can `approve`, `reject` (a reason is required), `cancel`, and `resume`. The app refreshes every 2 seconds.

## Daemon connection

The app uses the default state directory: `GOWORKER_STATE_DIR` when set, otherwise `goworker` inside the user configuration directory (`~/Library/Application Support/goworker` on macOS). To use another directory, set `GOWORKER_STATE_DIR` before launching the app.

At launch the app asks the daemon on `<state dir>/hub.sock` for its tasks. If nothing answers within one second, it starts `goworker --state-dir <dir> serve` in the background and waits up to 5 seconds for the socket. It looks for `goworker` next to the app executable first, then on `PATH`. The daemon keeps running when the app quits, and its output goes to `<state dir>/logs/daemon.log`.

If the daemon cannot be started, the window shows the error and the command to run by hand:

```sh
goworker --state-dir <dir> serve
```

The control socket does not report the pause flag, so the app shows the hub as paused while any task is `interrupted`.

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

This module pins Wails v3.1.0. Go embeds the browser assets at build time. The build requires no Wails CLI, Node.js, or running daemon. The module depends on the root module through a local `replace` directive.

Select a task with a pointer, or use Tab and Enter. The Up and Down arrows move through tasks when a task button has focus, and Home and End select the first and last tasks. Expand event payloads and step evidence for the full recorded values. Approval subject details stay expanded so the full `subject_hash` remains visible when confirming a decision.

## Webview routes

Wails serves these routes inside its webview asset handler. They are not network listeners; each one calls the daemon over its Unix socket.

- `GET /snapshot.json`
- `POST /approvals/{id}` (`{approve, hash, reason?}`)
- `POST /tasks/{id}/cancel`
- `POST /resume`

Task, event, and approval shapes follow the [control socket API](../docs/API.md). Daemon error codes reach the window unchanged; an unreachable daemon is reported as `DAEMON_UNAVAILABLE`.

## Verify

Run the [coverage checks](../docs/CONTRIBUTING.md#verification) from `desktop/`. For webview or asset changes, also [run the production preview on macOS](#run-on-macos) and exercise the affected views.
