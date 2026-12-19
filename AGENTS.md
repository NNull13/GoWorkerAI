# AGENTS.md

Instructions for AI agents and human contributors working on GoWorkerAI v2. Read this file first, then the document that covers your change (see [Where things are](#where-things-are)).

## Project in one paragraph

GoWorkerAI v2 is a local Go daemon (`goworker serve`) that runs one task at a time through agent CLIs. The `goworker` CLI submits work, reads status, cancels, and handles approvals. SQLite is the durable queue, configuration store, approval store, and audit log. The MVP runs only for a trusted local operator. It starts with a fake runner and then adds the real Codex CLI. A desktop app (planned, ADR 0002) shows state and events and decides approvals, as one more client of the same local socket.

## Where things are

| File | Purpose |
| --- | --- |
| `README.md` | Status, quickstart, command reference. |
| `CHANGELOG.md` | Work log: what changed, how it was verified, what is open. Read it first when resuming. |
| `docs/ARCHITECTURE.md` | MVP architecture, invariants, state machine, trust model. |
| `docs/API.md` | Control socket contract: endpoints, errors, event feed. Every client depends on it. |
| `docs/CONFIGURATION.md` | Manifest, task requests, validation, publication, error codes. |
| `docs/ROADMAP.md` | Milestones, acceptance tests, vision, open decisions. |
| `docs/CONTRIBUTING.md` | Workflow, commit rules, extension rules. |
| `docs/adr/` | Architecture decision records. ADR 0001 sets the hexagonal layout and dependency rules. ADR 0002 sets the desktop app. |
| `docs/STATE.md` | SQLite invariants, state transitions, approval records, and recovery. |

Legacy v1 code in the repository root is preserved. Do not delete or rewrite it as part of v2 work unless the user asks for that change.

## Non-negotiable rules

1. **Docs move with code.** Update affected public Markdown in the same commit.
2. **Coherent, reversible commits.** One logical change per commit. Each commit should build and pass `go test`. Do not mix refactors with behavior changes. Do not force-push shared history.
3. **No unrelated changes.** Do not reformat, rename, or "tidy" files outside the task.
4. **No credentials in history.** Never commit tokens, API keys, passwords, `.env` files, real operator manifests containing secrets, or state directories. Configuration stores secret *references* (for example `env:NAME`), never values. Never log secret values. If a secret reaches a commit, stop and tell the user. Do not rewrite history on your own.
5. **One owner of state.** Only the daemon decides task transitions. Do not add a second place that changes task or approval state. Clients (CLI, desktop app, connectors) act only through the control socket in [docs/API.md](docs/API.md) and never open the SQLite file.
6. **Confirm after persist.** Any success returned to a client must follow a committed SQLite transaction.
7. **Trusted local only.** Do not add network listeners, remote ingress, or `isolation: none` paths for untrusted input. Discord, IMAP, webhooks, and SMTP are out of scope until the roadmap says otherwise.
8. **Every extension ships its test.** A new runner, command, or effect comes with contract tests, a `doctor` check where applicable, and a cancellation case.
9. **Feature vs vision.** Document what is implemented as implemented. Mark everything else as planned or vision. Do not describe unbuilt behavior in the present tense.

## Go style

Follow [Effective Go](https://go.dev/doc/effective_go) and [Go Code Review Comments](https://go.dev/wiki/CodeReviewComments).

- Write documentation and code comments in English.
- Format with `gofmt`. `go vet ./...` and `go test -race ./...` must pass before a commit.
- Use `any` instead of `interface{}`.
- Keep interfaces small and define them in the package that consumes them.
- Wrap errors with `%w` and add context. Compare with `errors.Is` and `errors.As`. Use sentinel errors for codes that the CLI maps to exit codes.
- `context.Context` is the first parameter of functions that block or do I/O. Honor cancellation and deadlines.
- No global mutable state. Pass dependencies explicitly.
- No `panic` for expected failures in library code.
- Package names are short, lowercase, and do not repeat the package path (`store.Store`, not `store.StoreStore`).
- Named return values only when the function is short and the names clarify the result. Naked `return` only in very short functions. Otherwise return values explicitly.
- Comments: avoid them unless they explain something complex, such as a concurrency invariant, transaction ordering, or process-group handling. Do not restate what the code does.
- Exported identifiers get doc comments that state the contract: behavior, inputs that matter, errors returned, and concurrency guarantees. Start the comment with the identifier name. Do not write filler such as "Foo is a function that foos".
- Tests are table-driven where it helps. Use `t.TempDir()`. Default tests use the fake runner and make no network calls and need no credentials.

## Verification

For code changes, run from the module root:

```text
gofmt -l .
go vet ./...
go test -race ./...
```

For the desktop module, also build it from `desktop/` (see `desktop/README.md` once it exists).

Once the CLI exists, also run the fake smoke flow in [README.md](README.md#quickstart-fake-smoke). Report failing output verbatim. Do not claim a check passed if you did not run it.

For documentation-only changes, say so in the commit message and state that no code was run.
