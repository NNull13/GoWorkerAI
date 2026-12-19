# AGENTS.md

GoWorkerAI is a Go daemon for running local agent CLIs. Its command-line client uses a Unix socket. SQLite owns the FIFO queue, configuration revisions, approvals, and audit events. The current runtime serves a trusted local operator and runs one task at a time, including while it waits for approval.

## Read only what the change needs

- [README](README.md) for setup, commands, and supported behavior.
- [Architecture](docs/ARCHITECTURE.md) and [state](docs/STATE.md) for ownership, guarantees, and recovery.
- [Configuration](docs/CONFIGURATION.md) and [socket API](docs/API.md) for contracts.
- [Contributing](docs/CONTRIBUTING.md) for the review and commit process.
- [Changelog](CHANGELOG.md) for user-visible changes.

Maintainers with local context should also read `.dev/HANDOFF.md` when present. Detailed plans, task ownership, session notes, and unreleased designs stay under `.dev/`. Public contributors can understand, build, test, and improve the project using the tracked files. Coordinators provide delegates only the context their task needs.

## Working rules

1. **Docs move with code.** Update the relevant English Markdown in the same commit when behavior, configuration, architecture, tests, commands, or contributor guidance changes. Add user-facing changes to the changelog. Save private task status and verification in the local handoff or work log.
2. **Keep commits coherent and reversible.** Separate refactors from behavior changes. Work with the maintainer on `develop`. Never rewrite a shared branch without explicit authorization.
3. **Use the operator's Git identity.** Automated changes made on behalf of the operator use their configured `user.name` and `user.email` for both author and committer. Check `git var GIT_AUTHOR_IDENT` and `git var GIT_COMMITTER_IDENT` before committing. Keep AI names and automated co-author trailers out of the commit. Preserve attribution on existing human contributions.
4. **Keep the state boundary.** The daemon owns task transitions, commits before confirming, and exposes its control socket to clients. Clients do not write SQLite directly. The current trust model is local only.
5. **Keep risks visible.** Document implemented behavior separately from proposals. Leave uncertain outcomes visible and verify the failure cases your change touches. Keep credentials, personal paths, runtime artifacts, and private context out of commits.
6. **Coordinate shared code.** Give parallel work bounded responsibilities and disjoint files. Agree on shared contracts first. The coordinator integrates shared files and verifies the combined result.

## Go style

Follow [Effective Go](https://go.dev/doc/effective_go) and [Go Code Review Comments](https://go.dev/wiki/CodeReviewComments).

- Use `any` in place of `interface{}`. Prefer concrete types and small consumer-owned interfaces.
- Format with `gofmt`. Use readable names, clear errors with context, and explicit dependencies.
- Honor context cancellation and deadlines. Keep ownership and cleanup understandable.
- Use named returns when the names clarify the contract. Naked returns belong in short, clear functions.
- Write code comments and documentation in English. Document meaningful exported contracts and explain complex invariants where needed. Avoid comments that restate the code.

## Completion check

Review the diff, confirm each acceptance criterion with concrete evidence, and check that the public docs match the code. Run `go vet ./...` and `go test -race ./...` for Go changes. Run the [fake smoke flow](README.md#quickstart-fake-smoke) for CLI or runtime changes. Report failed or skipped checks. Record the outcome in the local task board when one is present.
