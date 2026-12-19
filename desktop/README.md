# GoWorkerAI desktop preview

The Wails desktop preview displays a fixed, read-only snapshot of the hub. It opens on the task holding the worker slot and shows the FIFO queue, event history, pending approval, and attached step evidence. The header identifies fixture mode. Evidence paths are display strings, and evidence output is embedded in the snapshot.

## Run on macOS

Install Go 1.26 or later and the Xcode Command Line Tools. From the repository root, run:

```sh
cd desktop
go run -tags production .
```

To build a standalone development executable:

```sh
go build -tags production -o /tmp/goworkerai-desktop .
/tmp/goworkerai-desktop
```

This module pins Wails v3.1.0. Go embeds the browser assets and fixture at build time. The build requires no Wails CLI, Node.js, or running daemon.

Select a task with a pointer, or use Tab and Enter. The Up and Down arrows move through tasks when a task button has focus, and Home and End select the first and last tasks. Expand event payloads, approval subject details, and step evidence for the full recorded values.

## Fixture contract

[`testdata/snapshot.json`](testdata/snapshot.json) supplies a fixed UTC capture time, the hub's paused flag and configuration revision, FIFO-ordered tasks, events keyed by task ID, and pending approvals. The fixture depicts an unpaused hub with an approval holding its single worker slot and two tasks waiting. The queue also shows succeeded, failed, and cancelled runs.

Task, event, and approval shapes follow the [control socket API](../docs/API.md). The capture time, mode, and hub paused flag are fixture metadata. Wails serves the combined snapshot at `GET /snapshot.json` inside its webview asset handler. The desktop process has no listener for that route, makes no daemon or database calls, and exposes no mutations.

## Verify

Run the [coverage checks](../docs/CONTRIBUTING.md#verification) from `desktop/`. For webview or asset changes, also [run the production preview on macOS](#run-on-macos) and exercise the affected views.
