# GoWorkerAI desktop preview

The Wails desktop app runs against an embedded, in-memory fixture snapshot of the hub. It shows the FIFO queue, event history, pending approval (with expanded subject details and full `subject_hash`), and hub state. Operator actions (`approve`, `reject` with a required reason, `cancel`, and `resume`) update the in-memory fixture state through the same JSON shapes and error codes as the [control socket API](../docs/API.md). Live daemon integration arrives in a later task.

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

This module pins Wails v3.1.0. Go embeds the browser assets and fixture at build time. The build requires no Wails CLI, Node.js, or running daemon.

Select a task with a pointer, or use Tab and Enter. The Up and Down arrows move through tasks when a task button has focus, and Home and End select the first and last tasks. Expand event payloads and step evidence for the full recorded values. Approval subject details stay expanded so the full `subject_hash` remains visible when confirming a decision.

## Fixture contract

[`testdata/snapshot.json`](testdata/snapshot.json) supplies a fixed UTC capture time, the hub's paused flag and configuration revision, FIFO-ordered tasks, events keyed by task ID, and pending approvals. The fixture depicts an unpaused hub with an approval holding its single worker slot and two tasks waiting. The queue also shows succeeded, failed, and cancelled runs.

Task, event, and approval shapes follow the [control socket API](../docs/API.md). Wails serves these routes inside its webview asset handler with no TCP listener, daemon, or database calls:

- `GET /snapshot.json`
- `POST /approvals/{id}` (`{approve, hash, reason?}`)
- `POST /tasks/{id}/cancel`
- `POST /resume`

## Verify

Run the [coverage checks](../docs/CONTRIBUTING.md#verification) from `desktop/`. For webview or asset changes, also [run the production preview on macOS](#run-on-macos) and exercise the affected views.
