# Changelog

User-visible changes on `develop`.

## Unreleased

- Added the local `goworker` daemon and CLI, with a durable FIFO queue and one active task at a time.
- Added a public Go client for the daemon's Unix socket. The CLI shares that implementation.
- Added a macOS desktop fixture preview for the task queue, event timeline, approval evidence, and hub state.
- Added in-memory operator actions (`approve`, `reject` with required reason, `cancel`, and `resume`) to the desktop fixture preview, keeping the full approval `subject_hash` visible and mapping API error codes to plain-word messages.
- Added strict YAML and JSON configuration, immutable revisions, and confirmation before publishing changes to execution authority.
- Added approval gates bound to the reviewed workspace evidence, plus task inspection, cancellation, and recovery.
- Added a no-credentials fake runner and a Codex CLI adapter. The adapter has fixture coverage. A smoke run with the installed Codex CLI is still pending.
- Fixed Codex workspace-mode selection and executable lookup in `doctor`.
- Raised the minimum Go version to 1.27 and upgraded dependencies, including `modernc.org/sqlite` 1.64 and `golang.org/x/crypto` 0.62.
- Added `goworker init`, which writes a starter manifest for the current Git repository with `fix-issue`, `write-tests`, and `review-only` workflows. Example workflows are in `examples/`.
- Added `config apply --expect current`. `approvals show` now prints the exact `approve` and `reject` commands on stderr.
- Workspace evidence now enforces its 4 MiB capture limit. A larger diff fails the step instead of being stored in full.
- Error messages from agent runs now start with the adapter name (`codex:`, `command:`) instead of `runner:`.
- CI now runs `govulncheck` and builds and tests the desktop app on macOS. Added a GoReleaser configuration for macOS and Linux release archives with checksums.
