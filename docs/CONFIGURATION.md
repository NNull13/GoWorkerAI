# Configuration

This document defines the operator manifest, the task request, and the publish and submit rules.

## Three contracts

1. **Manifest** (operator, published with `config apply`). Executables, projects, profiles, workflows, approvals. Versioned with `apiVersion: goworker/v1`, independent of the binary version.
2. **Task request** (`submit`). A workflow name, a project, inputs, and an optional key.
3. **Admission metadata** (daemon). Operator identity, active revision, assigned `task_id` and `seq`.

## Manifest

### Decoding rules

- YAML and JSON decode into the same strict Go model.
- Unknown keys are rejected. Duplicate keys are rejected, including duplicate map keys.
- Map keys are IDs for projects, profiles, and workflows. Step IDs must be unique within a workflow.
- References may point only to earlier steps.
- Comments and key order do not affect the digest.

### Top-level keys

| Key | Required | Meaning |
| --- | --- | --- |
| `apiVersion` | yes | Must be `goworker/v1`. |
| `executables` | no | Map from adapter name to absolute executable path. Example: `codex: /opt/goworker/bin/codex`. |
| `projects` | yes | Map from project ID to project settings. |
| `profiles` | yes | Map from profile ID to agent profile. |
| `workflows` | yes | Map from workflow name to an ordered list of steps. |
| `approvals` | no | `timeout` for pending approvals. Default: `24h`. |

### `projects`

| Field | Required | Meaning |
| --- | --- | --- |
| `root` | yes | Absolute path to the repository. |
| `check.argv` | yes | Fixed command as an argv array. No shell string. |
| `check.timeout` | no | Duration. Applies to the check process group. |

### `profiles`

| Field | Required | Meaning |
| --- | --- | --- |
| `adapter` | yes | `fake` or `codex` in the MVP. |
| `model` | no | Passed to the adapter if it supports models. Otherwise the default of the CLI is used. |
| `instructions` | one of | Inline text. Mutually exclusive with `instructions_file`. |
| `instructions_file` | one of | Path relative to the manifest directory. Must stay inside that directory. Read and stored at apply time. |
| `isolation` | yes | `none` in the MVP. Valid only for manual, trusted runs. |
| `timeout` | yes | Duration for the agent process. |
| `native.shell` | yes | `none`, `read-only`, or `workspace`. The adapter must be able to enforce it, or the step fails before starting. |
| `native.mcp` | yes | List of MCP servers. Empty in the MVP. |

### `workflows`

Each workflow has:

- `projects`: list of project IDs the workflow may run against.
- `inputs`: map of input name to definition (see below).
- `steps`: ordered list.

Step types:

| Type | Fields | Behavior |
| --- | --- | --- |
| `agent` | `id`, `profile` | Runs the profile's adapter in the task workspace. |
| `check` | `id` | Runs the `check.argv` of the project chosen at submit, in the task workspace. |
| `approval` | `id`, `of` | Creates a `checkpoint` approval for the earlier steps named in `of`. |


### Input definitions

| Field | Required | Meaning |
| --- | --- | --- |
| `type` | yes | `string`, `integer`, or `boolean`. |
| `required` | no | Default `false`. |
| `max_bytes` | for `string` | Maximum UTF-8 size of the value. |

Inputs are data. They are serialized as JSON values and never interpolated into commands, flags, paths, or environment variables. Input values do not change the profile, workspace, executable, tools, or approval rules.


### `approvals`

| Field | Required | Meaning |
| --- | --- | --- |
| `timeout` | no | Duration after which a pending approval expires and counts as a rejection. |


## Example: fake smoke

Use this manifest for the no-credentials smoke flow in [README](../README.md#quickstart-fake-smoke). The `root` path must be an existing Git repository with a commit.

```yaml
apiVersion: goworker/v1
projects:
  sandbox:
    root: /absolute/path/to/sandbox
    check: {argv: ["true"], timeout: 1m}
profiles:
  fake-dev:
    adapter: fake
    instructions: "Simulated run for smoke testing."
    isolation: none
    timeout: 1m
    native: {shell: none, mcp: []}
workflows:
  demo:
    projects: [sandbox]
    inputs:
      issue: {type: string, required: true, max_bytes: 2000}
    steps:
      - {id: implement, type: agent, profile: fake-dev}
      - {id: test, type: check}
      - {id: review, type: approval, of: [implement, test]}
approvals:
  timeout: 24h
```

## Example: Codex profile

The adapter has fixture coverage. Use `goworker doctor` to check the installed executable.

```yaml
apiVersion: goworker/v1

executables:
  codex: /opt/goworker/bin/codex

projects:
  backend:
    root: /work/backend
    check:
      argv: [go, test, ./...]
      timeout: 5m

profiles:
  senior-dev:
    adapter: codex
    instructions: "Fix the problem in the assigned workspace."
    isolation: none
    timeout: 20m
    native:
      shell: workspace
      mcp: []

workflows:
  fix:
    projects: [backend]
    inputs:
      issue: {type: string, required: true, max_bytes: 8000}
    steps:
      - {id: implement, type: agent, profile: senior-dev}
      - {id: test, type: check}
      - {id: review, type: approval, of: [implement, test]}

approvals:
  timeout: 24h
```

## Validation

`goworker config validate FILE` runs offline and reports errors with a code and a path. It checks:

- Structure and types (strict decoding).
- Unique keys and step IDs.
- Forward references between steps.
- Unknown profiles, projects, or workflows.
- Input definitions and `max_bytes`.
- Path containment for `instructions_file`.
- Whether the profile's native controls can be enforced by its adapter. This is checked at validation when the adapter is known, and again before each step starts. A step whose controls cannot be enforced fails before it starts, without weakening the policy.

A failed validation stores nothing.

## Publishing

`goworker config apply FILE --expect REVISION|none`:

1. Validates the manifest.
2. Reads `instructions_file` contents and stores them in the revision.
3. Computes the digest of the normalized manifest.
4. Inside one transaction, checks that the active revision equals `--expect` (`none` means no active revision), then stores the revision and makes it active.

If another apply changed the active revision first, the command fails with `REVISION_CONFLICT`. The winning revision stays active. Tasks already admitted keep their own revision.

If a new manifest changes execution authority, review the reported changes before repeating `config apply` with `--yes`. `serve` can start with no active revision. Admission then fails with `NO_ACTIVE_CONFIG`.


## Submitting

`goworker submit WORKFLOW --project PROJECT --input FILE [--key KEY]`

- `FILE` is a JSON object with one member per input. Reading from stdin is also supported.
- The daemon checks the workflow, the project membership, and every input against its definition. It rejects unknown members.
- Admission stores the request, the pinned revision, `task_id`, and `seq` in one transaction, then replies.

Example request:

```json
{"issue": "The cancellation test leaves the task running."}
```

```text
goworker submit fix --project backend --input request.json --key fix-cancel-01
goworker watch t_0001
```

Task and approval IDs in examples are illustrative.

## Error codes

### Manifest and input validation

`config validate` prints these codes with a dotted path, for example `workflows.fix.steps[2].of[0]`. Through the daemon they arrive inside `CONFIG_INVALID` (manifest) or `INPUT_INVALID` (task inputs). Codes are stable; messages may change.

| Code | Meaning |
| --- | --- |
| `IO` | The manifest or a referenced file cannot be read. |
| `SYNTAX` | The document is not valid YAML or JSON. |
| `UNSUPPORTED_YAML` | Multiple YAML documents, anchors, or explicit tags. |
| `DUPLICATE_KEY` | A key appears twice in one object. |
| `UNKNOWN_FIELD` | A field that the schema does not define. |
| `INVALID_TYPE` | A value has the wrong type, for example `[true]` where strings are expected. |
| `TOO_LARGE` | The document is nested too deeply or the stored snapshot exceeds its size limit. |
| `REQUIRED` | A required field or section is missing. |
| `INVALID_VALUE` | A value is out of range or inconsistent, for example `timeout` without `argv` or an empty argument. |
| `INVALID_ID` | An ID does not match the allowed pattern. |
| `INVALID_PATH` | A path is not allowed: wrong manifest extension, a project root at `/`, or an `instructions_file` outside the manifest directory. |
| `INVALID_DURATION` | A duration cannot be parsed or is out of range. |
| `CONFLICT` | Mutually exclusive fields, such as `instructions` and `instructions_file`. |
| `UNSUPPORTED` | A setting the MVP does not support, such as native MCP or `container` isolation. |
| `UNSUPPORTED_API_VERSION` | `apiVersion` is not `goworker/v1`. |
| `UNKNOWN_ADAPTER` | A profile names an adapter that does not exist (`fake`, `command`, `codex`). |
| `UNKNOWN_PROJECT` | A workflow references a project that does not exist. |
| `UNKNOWN_PROFILE` | A step references a profile that does not exist. |
| `UNKNOWN_STEP` | A step references a step ID that does not exist. |
| `DUPLICATE_STEP` | Two steps in one workflow share an ID. |
| `FORWARD_REF` | A step refers to itself or to a later step. |
| `INPUT_INVALID` | An input is missing, has the wrong type, or exceeds `max_bytes`. |

### Daemon

The daemon returns these in the error body of the control socket. See [API](API.md#errors) for the HTTP status and CLI exit code of each.

| Code | Meaning |
| --- | --- |
| `CONFIG_INVALID` | The manifest failed validation. The message lists the validation codes above. |
| `EXPECT_REQUIRED` | `config apply` was sent without `--expect`. |
| `REVISION_CONFLICT` | `--expect` does not match the active revision. |
| `AUTHORITY_CONFIRMATION` | The new manifest grows or changes authority and `--yes` was not given. |
| `NO_ACTIVE_CONFIG` | Admission was attempted with no published revision. |
| `INPUT_INVALID` | Task inputs failed validation. |
| `IDEMPOTENCY_CONFLICT` | The same key was used with a different request. |
| `INVALID_REQUEST` | The request body is malformed or has unknown fields. |
| `REASON_REQUIRED` | `reject` was sent without a reason. |
| `EVIDENCE_CHANGED` | The workspace changed after the approval subject was recorded. |
| `POLICY_CHANGED` | Authority for the task changed after the approval was recorded. The approval is superseded. |
| `NOT_FOUND` | The task, approval, or revision does not exist. |
| `CONFLICT` | The transition is not allowed in the current state. |
| `INTERNAL` | Unexpected server error. |

Exit codes are listed in the [README](../README.md#exit-codes).

## Secrets

- Configuration stores references only, for example `env:NAME`. The MVP needs no secrets, because the fake runner does not call services.
- Revisions and audit records keep the reference, never the value.
- Values are resolved only when an integration uses them. None exist in the MVP.
