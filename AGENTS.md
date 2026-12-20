# AGENTS.md

GoWorkerAI is a local, provider-neutral control plane for orchestrating multi-agent teams (`Codex`, `Claude Code`, `Antigravity`, plus `fake`) through declarative workflows, strict guardrails, and an auditable SQLite event log. Model inference stays inside each provider's CLI; GoWorkerAI owns coordination, token/quota resilience, workspace isolation, and Human-on-the-Loop supervision. The daemon commits state and audit events to SQLite before confirming changes over the Unix socket, runs one task at a time in FIFO order (at most one unfinished task per project), and frees the execution slot while a task waits for approval or quota renewal.

## Product principles (keep every change aligned)

- **Human as Pilot (Human-on-the-Loop).** Agents work autonomously inside policy, while the user has live visibility (current step, progress, recent human-readable actions, quota/renewal status) and decisive intervention controls (approve, request changes, reject, cancel, step/task rollback, and provider hotswap).
- **Simple by default, powerful on demand.** Design the desktop UI (dark-mode only) for any human—not just daemon engineers. Lead with plain language, visual workflows/teams, and clear primary actions; tuck hashes, raw JSON, and low-level diagnostics under progressive disclosure.
- **Neutral multi-provider & token-frugal.** Combine multiple providers for independent viewpoints and quota resilience. Never waste tokens on unbounded agent chat: isolate memory between tasks, pass bounded structured handoffs and Git workspace artifacts instead of raw transcripts, and pause/resume or hotswap cleanly when a provider runs out of quota.

## Read only what the change needs

- Setup and CLI commands → [README](README.md).
- Package boundaries and changes to durable state → [Architecture](docs/ARCHITECTURE.md#package-boundaries) and [State](docs/STATE.md).
- Manifest or socket changes → [Configuration](docs/CONFIGURATION.md) or [API](docs/API.md).
- Coverage and review → [Contributing](docs/CONTRIBUTING.md#verification). Desktop setup → [Desktop guide](desktop/README.md).

For maintainer work, use `.dev/HANDOFF.md` when present. Keep plans, unreleased designs, and task notes under `.dev/`.

## Working rules

- Update the affected English docs in the same commit. Record user-visible changes in [CHANGELOG.md](CHANGELOG.md). Keep credentials, personal paths, runtime artifacts, and private context out of commits.
- Make each commit buildable and reversible. Separate refactors from behavior changes. Work with the maintainer on `develop` and get explicit authorization before rewriting a shared branch.
- Use the maintainer's configured Git identity when committing on their behalf. Verify author and committer with `git var GIT_AUTHOR_IDENT` and `git var GIT_COMMITTER_IDENT`. Preserve human attribution and omit AI co-author trailers.
- The interface is English by default and ships in English and Spanish. Every user-facing desktop string goes through the message catalog (`desktop/frontend/i18n.js`) with both `en` and `es` entries in the same change. CLI output, API messages, logs, code, and docs stay English. Agent output, diffs, and repository content are shown as-is.
- Give delegates an outcome, owned files, relevant contracts, and checks. Agree on shared contracts first. The coordinator integrates and verifies the combined result.

## Go style

Follow [Effective Go](https://go.dev/doc/effective_go) and [Go Code Review Comments](https://go.dev/wiki/CodeReviewComments).

- Use names that describe values in domain terms. Prefer single-purpose functions with clear control flow. Format with `gofmt`.
- Prefer concrete types. Use `any` in place of `interface{}` and keep interfaces small and owned by their consumers.
- Use named returns when the names clarify the contract. Use naked returns only in short, linear functions.
- Pass dependencies explicitly, add context to errors, and honor cancellation, deadlines, and cleanup.
- Write comments in English. Use GoDoc for meaningful exported contracts and explain invariants that the code alone cannot convey.

## Completion check

- Check package dependencies with `internal/archtest` and follow the [dependency rules](docs/ARCHITECTURE.md#dependency-rules).
- Cover changed behavior and relevant failures. Put unit tests in the matching `<name>_test.go`. Give integration tests their own files.
- Run vet and race tests with coverage in each affected Go module. Review coverage of the changed paths. Run the [fake smoke flow](README.md#quickstart-fake-smoke) for CLI or runtime changes.
- Check the diff and verify the acceptance criteria. Report incomplete or skipped checks and record the outcome in the local handoff or task board when available.
