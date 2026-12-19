# Contributing

Thanks for helping with GoWorkerAI. Read [AGENTS.md](../AGENTS.md) first. It holds the rules that apply to every change, human or agent.

## Setup

- Install the Go toolchain declared in `go.mod`.
- Install the agent CLI you want to test when testing Codex. The fake runner needs only Go and Git.
- Never place credentials in the repository or in example manifests. Use secret references (`env:NAME`).

The core module path is `github.com/NNull13/GoWorkerAI`. Build the CLI with `go build ./cmd/goworker` from a checkout. The module path also lets independent clients import public packages from this repository.

The desktop preview has its own Go module. Run its checks from `desktop/` when changing the preview. See the [desktop guide](../desktop/README.md).

## Workflow

1. Open or pick an issue with a clear expected outcome. Discuss broad design changes before implementing them.
2. Make one logical change. Keep the diff limited to that change.
3. Update the affected docs in the same change: `README.md` for commands and status, `docs/ARCHITECTURE.md` for design and invariants, `docs/API.md` for socket endpoints and wire types, `docs/CONFIGURATION.md` for manifest fields and error codes, and `AGENTS.md` for rules.
4. Add or update tests. Run the checks in [AGENTS.md](../AGENTS.md#completion-check).
5. Commit with a message that states what changed and why.

## Commit rules

- **Coherent.** A commit does one thing. A refactor and a behavior change are two commits.
- **Reversible.** Reverting a commit must restore a working state. Do not leave a schema change in one commit and its only reader in another.
- **Buildable and tested.** Each commit builds and passes `go test`.
- **Authorship.** Use your own Git identity. Agent-assisted commits created for a maintainer use that maintainer’s identity and omit automated co-author trailers. Preserve authorship on contributed commits.
- **Docs included.** A commit that affects behavior, configuration, architecture, tests, or commands includes the Markdown that describes it. Agent context must stay current with the code.
- **No unrelated edits.** No formatting sweeps, no renames outside the change, no drive-by fixes in legacy code.
- **No secrets.** Check the diff for tokens and keys before committing. Do not commit state directories or local manifests with real paths.

## Extension rules

Each rule applies to every extension.

1. **State has one owner.** A change must not add a second place that decides transitions.
2. **Commit before confirm.** A success returned to a client must follow a committed transaction.
3. **Uncertainty is visible.** An ambiguous outcome becomes `interrupted` with a clear reason. It never becomes a silent success.
4. **Each extension brings its test.** A new runner, source, or effect ships with:
   - a contract test suite that runs against the fake or a simulated CLI,
   - a `doctor` check where a real tool is involved,
   - a cancellation test.

Specific extension points:

| Extension | Needs |
| --- | --- |
| New agent adapter | Config fields, supported capabilities, output fixtures for each supported version, cancellation test, `doctor` check. |
| New input or workflow field | Type rules in [CONFIGURATION](CONFIGURATION.md), validation error codes, fixture for each error. |
| New effect | Approval subject definition, effect key, idempotency behavior, reconciliation for uncertain results. |

## Code review checklist

- [ ] Follows [AGENTS.md](../AGENTS.md#go-style): `any` instead of `interface{}`, small interfaces, wrapped errors.
- [ ] Comments only where logic is complex. Exported identifiers have meaningful doc comments.
- [ ] Named returns only in short, clear functions.
- [ ] No transition logic outside the scheduler and its store.
- [ ] Tests cover the failure modes that the change touches.
- [ ] Docs updated in this commit.
- [ ] No credentials, personal data, or local paths in the diff.

## Reporting security issues

Do not open a public issue for a vulnerability. Report it privately to the project maintainers through the channel listed in the repository once one is set up. Include the affected version or commit, reproduction steps, and the impact you observed.

The MVP trusts the local operator. Reports about untrusted input are in scope even though the MVP does not accept it yet, because they show where the trust boundary must hold.
