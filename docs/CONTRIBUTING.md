# Contributing

Read [AGENTS.md](../AGENTS.md) for repository rules, Go style, and commit authorship.

## Setup

- Install the Go toolchain declared in `go.mod`.
- Install the agent CLI you want to test when testing Codex. The fake adapter needs only Go and Git.
- Never place credentials in the repository or in example manifests. Manifests do not hold secrets and have no secret references. Provider CLIs keep their own authentication, so sign in with the provider's tool.

The core module path is `github.com/NNull13/GoWorkerAI/v2`. Build the CLI with `go build ./cmd/goworker` from a checkout. The module path also lets independent clients import public packages from this repository.

`client/testdata/contract.golden` lists the exported types, JSON field names and constants of the `client` package, which are the public contract. A change to them fails `go test ./client` until you review it and run `go test ./client -run Contract -update-contract`.

After a change to the dependencies of the core module, regenerate the license notices that releases ship with `go test ./internal/archtest -run ThirdPartyNotices -update-notices`.

The window has its own Go module. Run its checks from `desktop/` when you change it. See the [desktop guide](../desktop/README.md).

## Workflow

1. Open or pick an issue with a clear expected outcome. Discuss broad design changes before implementing them.
2. Use the normal entry point for the feature and keep the diff focused on that outcome.
3. Update the relevant docs using the [reading guide](../AGENTS.md#read-only-what-the-change-needs). Keep public guidance grounded in supported behavior and explicit extension contracts.
4. Add or update tests and run the checks below.
5. Commit with a message that states what changed and why.

## Verification

Give each production file one matching unit test file for its unit-level behavior. Put new unit tests for `inputs.go` in `inputs_test.go`, and those of the window script `board.js` in `desktop/board_test.go`. Besides them, a folder may have one `integration_test.go` for behavior across components, one `contract_test.go`, and one `helpers_test.go` without tests of its own. `internal/archtest` checks it. Add a regression test for bug fixes and exercise the failure paths affected by the change, such as cancellation, invalid input, or stale approval.

Run these commands from the root module or `desktop/`, as appropriate. Run them in both directories when both modules change.

```sh
coverage_dir=$(mktemp -d)
go vet ./...
go test -race -coverprofile="$coverage_dir/coverage.out" ./...
go tool cover -func="$coverage_dir/coverage.out"
```

Go reuses the result of a package whose code and inputs did not change. It tracks the environment variables that the test process reads, and the files and directories it reads inside its own module. Those files are keyed by absolute path, so read repository fixtures through `go:embed` for another checkout to reuse the result, and write them to a temporary directory when another program needs them. `os.Getwd` and `filepath.Abs` on a relative path also tie the result to the checkout. A test that runs another program on repository files must embed, read or list them; otherwise a cached pass hides a later failure. Tests that read files they cannot embed, such as nested modules, go in `internal/archtest`. Write scripts that stand in for a CLI with `internal/clitest`, which avoids the macOS scan of each new executable. The desktop tests build the core module, which Go does not track from `desktop/`, so run them with `-count=1`. Before merging, run the race tests of both modules once with `-count=1`, which ignores cached results.

Review coverage of the changed functions. Use `go tool cover -html="$coverage_dir/coverage.out"` to inspect uncovered statements. Check branches against test assertions, since Go reports statement coverage. Run the [example with the simulated agent](OPERATING.md#example-with-the-simulated-agent) for CLI and runtime changes. CI (`.github/workflows/go.yml`) runs on each push to `develop` and `master`:

- **Core:** build, vet, `go test -race`, `govulncheck`, and a run as a system service.
- **Desktop app:** golangci-lint, vet, `go test -race`, `govulncheck`, build, and opening the window.
- **Quality:** golangci-lint with `.golangci.yml`, `go mod tidy -diff`, and shellcheck.
- **Packages:** the Docker image on amd64 and arm64, a Kubernetes cluster, and a rehearsal of the release, which installs the command with `scripts/install.sh`.

These run on Linux. The core and the desktop app are also checked on macOS (`.github/workflows/macos.yml`), only on pull requests to `master`, because hosted macOS runners are scarce. A check that GitHub cancelled because it found no runner says nothing about the code: run it again before you merge. After a change to the app bundle, run `desktop/package-macos.sh` on a Mac, or open a pull request, which [builds and opens it](#installers). After a change to the service, run `scripts/service-smoke.sh` there, from a user account without GoWorkerAI: the script uses the real service and state directory, and refuses to run where either exists.

To run the linter before each commit, enable the hook once per clone: `git config core.hooksPath .githooks`.

The tag-only release workflow (`release.yml`) repeats vet, race tests, and `govulncheck` before GoReleaser publishes. CI uses the toolchain pinned in each `go.mod`; bump it there. The [desktop guide](../desktop/README.md#development) covers preview verification.

## Installers

`.github/workflows/installers.yml` builds what people download: the `.dmg` for macOS, and a `.deb` and an AppImage for Linux on amd64 and arm64. It installs each one on a clean system, opens the window and checks that the daemon goes on without it. It runs:

- on a pull request to `develop` that changes the packaging;
- on a pull request to `master`, with everything that is about to be released. Download the files from **Artifacts** at the bottom of the page of the run, and try them before you tag;
- on a `v*` tag, where GoReleaser adds them to the draft release with `scripts/install.sh` and the archives of the command. All of them are in `checksums.txt`.

The links of the README and `install.sh` point to the latest release, so they work when the draft is published. Do not rename those files.

If GitHub finds no macOS runner for a tag, run the failed job again: nothing is published until every installer is there, and the commit keeps a failed check until then.

## Extension checks

See [Architecture](ARCHITECTURE.md#extension-boundaries) for ownership and dependency rules. Verify extension behavior with fixtures or a simulated service.

| Extension | Checks |
| --- | --- |
| Agent adapter | Configuration validation, supported capabilities, versioned output fixtures, cancellation, and `doctor` checks for the executable. |
| Input or workflow field | Type rules in [Configuration](CONFIGURATION.md), validation codes, and invalid-input fixtures. |
| Event source | Normalization, retry and deduplication through the admission contract. |
| Effect | Approval subject, idempotency, and reconciliation when the outcome is uncertain. |
| Desktop text | An `en` and an `es` entry for every new catalog key. The catalog test fails on a key missing in either language or used but not defined. Dates and numbers use the selected language, never the system locale. |

## Code review checklist

- [ ] The normal entry point exercises the change and existing callers remain compatible where the contract is unchanged.
- [ ] Package dependencies follow [Architecture](ARCHITECTURE.md#package-boundaries) and code follows [Go style](../AGENTS.md#go-style).
- [ ] Evidence covers the acceptance criteria, including relevant failures and changed code paths.
- [ ] New or changed desktop text exists in English and Spanish, and the app reads correctly in both.
- [ ] Public docs match the behavior and the diff follows the [working rules](../AGENTS.md#working-rules).

## Reporting security issues

Do not open a public issue for a vulnerability. Report it privately to the project maintainers through the channel listed in the repository once one is set up. Include the affected version or commit, reproduction steps, and the impact you observed.

The MVP trusts the local operator. Reports about untrusted input are in scope even though the MVP does not accept it yet, because they show where the trust boundary must hold.
