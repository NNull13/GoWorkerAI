# Control socket API

The current HTTP contract between the daemon and local operator clients.

Go programs can use the [typed socket client](../client/README.md). The CLI uses the same client.

- **Transport:** HTTP/1.1 over the Unix socket `STATE_DIR/hub.sock`, mode 0600. Clients use `http://local`.
- **Trust:** only the local operator, the user who owns the state directory, can connect.
- **Encoding:** JSON request and response bodies on the endpoints below. Unknown request fields are rejected.

## Errors

Errors returned by the endpoint handlers have `code` and `message` fields. An unmatched path or unsupported method can receive a plain HTTP error from the router.

```json
{"code": "REVISION_CONFLICT", "message": "human-readable detail"}
```

| Code | HTTP | CLI exit code | Meaning |
| --- | --- | --- | --- |
| `CONFIG_INVALID` | 400 | 2 | The configuration snapshot failed validation. |
| `EXPECT_REQUIRED` | 400 | 2 | Publication omitted the expected revision. |
| `INVALID_REQUEST` | 400 | 2 | The request body could not be decoded, has unknown fields, or exceeds the endpoint limit. |
| `INPUT_INVALID` | 400 | 2 | Invalid workflow, project, key length, or input object. |
| `NO_ACTIVE_CONFIG` | 400 | 2 | New admission requires a published configuration. |
| `REASON_REQUIRED` | 400 | 2 | Rejecting an approval requires a nonblank reason. |
| `NOT_FOUND` | 404 | 3 | The task, approval, or configuration is missing. |
| `REVISION_CONFLICT` | 409 | 4 | The expected revision differs from the active revision. |
| `AUTHORITY_CONFIRMATION` | 409 | 4 | The new configuration changes execution authority and requires confirmation. |
| `IDEMPOTENCY_CONFLICT` | 409 | 4 | The key already belongs to a different request. |
| `EVIDENCE_CHANGED` | 409 | 4 | The approval hash or workspace evidence no longer matches. |
| `POLICY_CHANGED` | 409 | 4 | Execution authority changed and the approval was superseded. |
| `CONFLICT` | 409 | 4 | A revision changed during admission or a transition conflicts with stored state. |
| `INTERNAL` | 500 | 1 | Unexpected server error. |

## Resources

```text
Task      {id, seq, revision, workflow, project, inputs, status, step, attempt_id?, reason?, delivery?, deduplicated}
Approval  {id, task_id, attempt_id, step, hash, subject, state, expires}
Revision  {id, data}
Event     {seq, kind, step, data, at}
```


Task `status`: `queued`, `running`, `cancelling`, `awaiting_approval`, `ready`, `succeeded`, `failed`, `cancelled`, `interrupted`. Approval `state`: `pending`, `approved`, `rejected`, `expired`, `cancelled`, `superseded`.

The approval `hash` is the SHA-256 digest of the serialized `subject` object. The subject covers these fields.

- `policy_revision` is the digest of the selected project's checkout and check command, the approval timeout, the ordered workflow step IDs, types, profile references and evidence references, and the referenced profiles' adapters, executable bindings, access and network settings, and isolation modes.
- `snapshot` is the digest of the workspace base commit and captured diff at the gate.
- `evidence` is the ordered list of reviewed steps. Each entry contains `step`, its `snapshot`, the diff path in `report`, the log path in `log`, and an optional bounded `output` excerpt.

Task `delivery`, when present, contains `branch` and the full `commit` ID recorded when the branch was created.

Revision `data` is the normalized manifest as base64-encoded JSON bytes. Event `data` is a JSON object whose fields depend on the event `kind`. Step completion events can include a bounded output excerpt and paths to the log and diff.

## Endpoints

| Method and path | Purpose | Status |
| --- | --- | --- |
| `GET /config` | Active revision. 404 when none. | Implemented |
| `POST /config` | Publish `{expected, config, confirm?}`. Use `"none"` for the first revision and send a self-contained normalized manifest as the `config` object. Body limit 2 MiB. | Implemented |
| `GET /tasks` | All tasks in `seq` order. | Implemented |
| `POST /tasks` | Submit `{workflow, project, inputs?, key?}`. Omitted inputs default to an empty object. Replies after commit. Body limit 128 KiB. | Implemented |
| `GET /tasks/{id}` | One task. | Implemented |
| `GET /tasks/{id}/events` | Events of one task, in order. | Implemented |
| `POST /tasks/{id}/cancel` | Request cancellation. | Implemented |
| `GET /approvals` | Pending approvals. | Implemented |
| `GET /approvals/{id}` | One approval with its subject. | Implemented |
| `POST /approvals/{id}` | Decide `{approve, hash, reason?}`. Send the full subject hash for either decision and a reason when rejecting. Body limit 32 KiB. | Implemented |
| `POST /resume` | Unpause the hub after recovery. | Implemented |
