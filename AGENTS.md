# AGENTS.md

GoWorkerAI is a local, provider-neutral control plane for orchestrating multi-agent teams (`Codex`, `Claude Code`, `Antigravity`, plus `fake`) through declarative workflows, strict guardrails, and an auditable SQLite event log. Model inference stays inside each provider's CLI; GoWorkerAI owns coordination, token/quota resilience, workspace isolation, and Human-on-the-Loop supervision. The daemon commits state and audit events to SQLite before confirming changes over the Unix socket, starts tasks in FIFO order within its dispatch limits (`max_slots`, and `max_parallel` per project and per team member; by default one task at a time and one unfinished task per project), and frees the execution slot while a task waits for approval or quota renewal.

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
- Write comments in English. Use GoDoc for meaningful exported contracts and explain invariants that the code alone cannot convey. Doc comments start with the identifier's name.
- Group imports in three blocks separated by a blank line: standard library, third-party modules, then this repository (`github.com/NNull13/GoWorkerAI/v2/...`).
- Name receivers with a short abbreviation of the type, the same in every method (`h *Hub`, `b *ClientBackend`), and keep a type's receivers all pointers or all values.
- Never shadow an imported package, a builtin (`max`, `len`, `new`), or a wider variable with a local name. Choose a name that says what the value is (`manifestPath`, `scriptBody`).
- Wrap errors with context using `fmt.Errorf("...: %w", err)`, test them with `errors.Is` and `errors.As` (never `==` or a type assertion), and combine several with `errors.Join`. Error strings are lowercase without trailing punctuation. Exported sentinels are named `ErrX`.
- Keep the least code that stays as clear and efficient: no redundant type conversions, no functions that only forward a call, no unused functions, constants, variables, parameters, or results. Delete code instead of commenting it out.
- Write unit tests as tables when the cases share the same arrange, act, and assert steps: a slice of structs with `name`, the inputs, and `want`/`wantErr`, run with `t.Run(tt.name, ...)`. Add `t.Parallel()` when cases are independent and `t.Helper()` in helpers. Tests that walk through a multi-step flow stay sequential.
- Keep `golangci-lint run` clean in both modules with the repository's `.golangci.yml`. A `//nolint` names one linter and gives the reason.

## Completion check

- Enable the style checks once per clone with `git config core.hooksPath .githooks`; the pre-commit hook lints the changed code in both modules.
- Check package dependencies with `internal/archtest` and follow the [dependency rules](docs/ARCHITECTURE.md#dependency-rules).
- Cover changed behavior and relevant failures. Put unit tests in the matching `<name>_test.go`. Give integration tests their own files.
- Run `golangci-lint run`, vet, and race tests with coverage in each affected Go module. Review coverage of the changed paths. Run the [example with the simulated agent](docs/OPERATING.md#example-with-the-simulated-agent) for CLI or runtime changes.
- Check the diff and verify the acceptance criteria. Report incomplete or skipped checks and record the outcome in the local handoff or task board when available.
